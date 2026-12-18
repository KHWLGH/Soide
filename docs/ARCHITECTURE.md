# 技术架构

本文档说明 Soide 的代码组织、线程与事件模型、内存治理与回滚管线、进程内存限额引擎、零扰保护机制以及零 CGO Windows 内核集成边界。

## 目录

- [仓库布局与模块职责](#仓库布局与模块职责)
- [线程、并发与事件驱动模型](#线程并发与事件驱动模型)
- [核心治理管线与状态流转](#核心治理管线与状态流转)
- [零扰保护与进程身份校验](#零扰保护与进程身份校验)
- [进程内存限额引擎](#进程内存限额引擎)
- [零 CGO Windows 集成与安全边界](#零-cgo-windows-集成与安全边界)

---

## 仓库布局与模块职责

```text
Soide/
├── cmd/soide/                 # 程序入口、Windows PE 资源清单（.ico / .manifest / .rc / .syso）
├── resources/                 # 编译期嵌入的高清应用图标（icon.png + embed 导出）
├── scripts/                   # 维护脚本（genicon.go：从源图生成 icon.png 与 7 档 .ico）
├── internal/
│   ├── config/                # 配置模型与校验、原子持久化、滚动日志、CLI 解析、版本信息
│   ├── winapi/                # 零 CGO Win32 / NTDLL / COM 封装（内存/电源/音频/Job/计划任务/钩子）
│   ├── engine/                # 治理引擎核心（Governor / Snapshotter / Reaper / Ledger / ExtGuard / ActivityLog）
│   └── ui/                    # MyGo Direct3D 11 / Mica 控制台、64×64 矢量托盘、悬浮面板与视图
├── docs/                      # 结构化使用指南、技术架构与开发指南
├── changelog/                 # 分版本更新日志正文（unreleased / 0.1.0 / 0.1.1 ...）
├── CHANGELOG.md               # 版本索引
└── build.ps1                  # Windows x64 一键资源编译与纯 Go 构建脚本
```

| 模块 | 核心文件 | 主要职责 |
| --- | --- | --- |
| `cmd/soide` | `main.go` | CLI 参数解析、父终端挂载、单实例锁协调、PanicGuard 兜底与 GUI / `-once` / `-headless` 模式分发 |
| `resources` | `icon.go`, `icon.png` | `//go:embed` 嵌入 256×256 透明源图标，统一供应窗口图标、系统通知与 UI 品牌图标 |
| `internal/config` | `config.go`, `cli.go`, `logger.go`, `version.go` | `Config` 默认值与边界归一化、通配符匹配、原子配置落盘（含损坏备份）、512 KB 滚动日志、单实例锁逻辑、`AppVersion` |
| `internal/winapi` | `ntdll.go`, `power.go`, `audio.go`, `job.go`, `privilege_task.go`, `tray_hook.go` | 纯 `syscall` 与 COM vtable 封装，不依赖 CGO 或任何 C/C++ 工具链 |
| `internal/engine` | `governor.go`, `snapshot.go`, `reaper.go`, `ledger.go`, `power_journal.go`, `ext_guard.go`, `activity.go` | 事件调度、全系统快照、9 项内核收割与反弹冷却、无损染色账本与崩溃恢复日志、物理/硬顶限额、WSL2 释放与环形活动日志 |
| `internal/ui` | `shell.go`, `tray_icon.go`, `tray_flyout.go`, `*_view.go`, `icons.go`, `presets_modal.go` | 六大主视图、亚克力悬浮面板、64×64 矢量数字托盘缓存渲染、16 套预设包与异步遥测刷新 |

---

## 线程、并发与事件驱动模型

Soide 坚持「**事件驱动优先、休眠零空转、状态单点归属**」的并发架构：

1. **MyGo 主线程（UI 线程）**：
   - 所有界面状态（`activeTab`、配置编辑草稿、托盘与窗口对象操作）严格在 UI 线程读取或通过 `runOnUI` 派发修改；跨线程高频读取的当前激活标签页通过 `activeTabAtomic` 同步，托盘句柄与持久化悬浮面板访问受互斥锁保护。
   - 后台清理、WSL2 释放、计划任务开关与配置落盘（含原子保存、`Governor.ApplyPolicy` 与解除限额/恢复进程回滚动作）全部经串行异步工作协程执行，滑块类改动带 180 ms 防抖，彻底避免阻塞 D3D11 渲染帧；窗口与悬浮面板活跃时动态提升 Go 内存软上限至 `128 MiB`，空闲关闭 10 秒后回落至 `32 MiB` 释放内存。
   - 托盘悬浮面板采用持久化单实例隐藏复用架构：打开前同步刷新 `<0.2 ms` 内存/缓存/电源读数、调用 `PrepareForegroundForTray` 预热前台激活并按实时托盘锚点重新定位；仅在 280 ms 启动宽限期内拦截 Windows 11 任务栏/溢出抽屉焦点的失焦回弹，同时支持「系统模糊 / 高性能纯色」材质动态切换。
2. **专用 WinEventHook 线程（`runtime.LockOSThread`）**：
   - 独立 OS 线程安装 `SetWinEventHook`（`EVENT_SYSTEM_FOREGROUND`）并运行轻量消息泵 `PumpMessageLoop`，实现**零轮询**前台窗口切换感知；退出时通过 `PostQuitToThread` 干净摘除钩子并退出线程。
3. **低内存内核事件监听线程**：
   - 通过 `CreateMemoryResourceNotification(LowMemoryResourceNotification)` 与手动重置停止事件 `WaitForTwoHandles` 阻塞等待；进入持续低内存时施加冷却节流，杜绝 CPU 空转。
4. **电源与显示状态回调解耦**：
   - `PowerSettingRegisterNotification` 回调仅在极短锁内更新电源/显示状态标志并向带缓冲的 `powerEvtCh` 投递合并唤醒信号，所有电源方案切换、进程快照与息屏/亮屏回滚均由独立的 `PowerEventLoop` 协程异步执行，彻底避免阻塞 Windows 电源回调线程或引发重入风险。
5. **解耦的多节奏维护循环**：
   - 单一 `MaintenanceLoop` 通过纯函数 `computeNextMaintenanceDelay` 动态计算下一次最近唤醒时刻，将托盘读数刷新（`TrayRefreshSeconds`，1–30s）、ProBalance 抗卡顿（2s）、两级 ISLC 守护（2s）、全屏 1ms 定时器检测（2s）、内存限额巡检（4s AC / 8s DC）、慢周期状态同步（10s AC / 20s DC）与定时巡检（`HouseKeepingIntervalSec`）完全解耦，息屏时冻结进入低功耗休眠。
6. **优雅关闭与异步任务追踪**：
   - `Governor` 维护 `stopCtx` / `stopCancel`、`wg` 与 `asyncWG`。调用 `Stop()` 时立即取消 `stopCtx`（级联中止正在进行的异步 WSL2 `wsl.exe` 子进程与轮询）、唤醒低内存等待句柄、注销电源通知、等待所有协程退出，并按序释放高精度定时器、解除全部限额与全量回滚账本。

---

## 核心治理管线与状态流转

```mermaid
flowchart TD
  TRIG["事件触发<br/>前台切换 / ProBalance / 定时巡检 / 阈值 / 定时 / ISLC / 手动 / 低内存"] --> SNAP["Snapshotter.Capture()<br/>NtQuerySystemInformation 单次系统快照"]
  SNAP --> FILTER["豁免与规则判定<br/>系统 · 内置白名单 · 用户白名单 · 前台树 · 精准音频 · 全屏游戏"]
  FILTER -->|"后台节能 / ProBalance"| LED["Ledger.ApplyBackgroundDye()<br/>记录基线 → EcoQoS + CPU/Memory/I/O 四层染色"]
  FILTER -->|"切回前台 / 退出"| RESTORE["Ledger.RestoreByPID / Restore*()<br/><0.1ms 极速恢复与整树无损还原"]
  FILTER -->|"两阶段内存收割"| REAP["Reaper.ReapAreas()<br/>阶段1 并行工作集+快清 / 阶段2 异步深度回收"]
  REAP --> REB["冷热分层与硬错误反弹退避<br/>防止热应用与高频分配进程发生换页抖动"]
  SNAP -->|"限额巡检"| EXT["ExtGuard.EnforcePersistentCaps()<br/>物理控载 (WorkingSet + 90% 温和修剪) / 硬顶 (Job Object)"]
```

### 两阶段 9 项清理与延迟分层

- **阶段 1（即时低延迟返回）**：基于单次 `NtQuerySystemInformation(SystemProcessInformation)` 快照筛选非豁免后台进程（`≥ 4 MB` 门槛，且支持非关键 Session 0 后台服务仅清工作集、不施加 EcoQoS 染色），结合最近失焦冷热分层与硬错误反弹冷却，通过 16 并发 Worker 执行工作集修剪（`EmptyWorkingSet` 或配额还原式 `SoftTrimProcessWorkingSet`），随后按勾选同步执行系统工作集、系统文件缓存、修改的文件缓存与低优/全部待机缓存清理。
- **阶段 2（可合并/可等待的后台异步后置）**：快速清理与插电自动清理会将较耗时的已勾选项目——`MemoryFlushModifiedList`（含跟进低优待机缓存清理）、`SystemRegistryReconciliationInformation` 与 `MemoryCombinePhysicalPages`——放到后台单通道串行执行，完成后按单调 `RunID` 与阶段 1 报告无乱序合并并刷新界面与日志；同步深度清理或单项清理执行前会自动取消待排队任务并等待进行中的阶段 2 结束，避免内核列表清理重叠。

---

## 零扰保护与进程身份校验

为了防止误伤前台交互、媒体播放或因 PID 快速复用误操作新进程，Soide 在 `Snapshotter` 与 `winapi` 层建立多层防护：

- **PID + CreateTime 双因子身份验证**：每个进程以 `ProcKey{PID, CreateTime}` 标识；任何打开句柄施加染色、修剪或限额前，均通过 `OpenVerifiedProcess` / `VerifyProcessCreateTime` 核对进程创建时间，杜绝 PID 复用竞争。
- **UWP 前台真实进程解析**：当前台窗口为 `ApplicationFrameHost.exe` 时，通过枚举子窗口精确解析底层真实 UWP 应用进程，并将其完整进程树纳入前台豁免。
- **全设备 WASAPI 音频感知与浏览器精准豁免**：同时枚举所有活跃播放（Render）与采集（Capture）音频端点上的活动会话 PID，带递增代际缓存（避免旧异步探测覆盖新结果）；对于 Chrome / Edge / Firefox 等多进程浏览器仅豁免发声子进程及其父级主进程链，让其余空闲后台标签页可正常回收。
- **全屏独占/游戏检测**：通过 `SHQueryUserNotificationState` 与窗口边界判定全屏应用状态，游戏期间自动抑制高内存自动清理与激进修剪。
- **内置保护微白名单**：默认保护系统桌面与核心进程、显卡驱动辅助容器、主流中文输入法、用户态代理/VPN、常用外设与桌面工具及主流虚拟机进程，且支持用户在 UI 中按项精细覆盖。

---

## 进程内存限额引擎

`ExtGuard` 负责将持久化规则（支持精确进程名与 `*`/`?` 通配符）实时映射到运行中的进程集合：

1. **多进程预算分配（`ComputePerPIDBudgets`）**：
   - 当 `MemoryCapAggregateMultiProc` 为 `true`（默认）且规则命中多个同类进程（例如浏览器主进程与渲染进程）时，按各进程当前内存占比动态切分总限额，并为每个进程保留安全下限，确保整组进程合计占用贴合目标预算。
2. **默认「物理控载」模式（`working_set`）**：
   - 通过 `SetProcessWorkingSetSizeEx` 写入物理工作集硬顶上限，并记录目标进程原始配额（`origMin` / `origMax` / `origFlags`）以便解除规则或退出时精确还原；无初始内存读数时自动通过 `K32GetProcessMemoryInfo` 查询实时工作集。
   - 超标或接近限额时通过短暂压低硬上限至预算的 **90%** 再恢复原上限的方式温和修剪溢出冷页（保留热页驻留），避免全清空引发硬错误掉帧，同时零 OOM 崩溃风险。
   - 用户自定义白名单自动豁免通配符内存限额，但针对特定进程名显式配置的精确限额规则仍保持生效。
3. **可选「严格硬顶」模式（`hard_commit`）**：
   - 在物理控载基础上创建匿名 Windows Job Object，启用 `JOB_OBJECT_LIMIT_PROCESS_MEMORY` 与 `JOB_OBJECT_LIMIT_SILENT_BREAKAWAY_OK`（防止误限制无关子进程），并将已校验 `CreateTime` 的进程加入 Job；退出或解除规则时关闭 Job 句柄恢复自由。

---

## 零 CGO Windows 集成与安全边界

- **零 CGO 与纯静态链接**：所有 Win32、NTDLL 与 COM 调用均通过标准库 `syscall.NewLazyDLL` 与手工定义的 COM vtable 分发完成，避免引入 C 编译器与额外 DLL 依赖。
- **最小权限与特权自检**：启动时请求 `SeProfileSingleProcessPrivilege`、`SeIncreaseQuotaPrivilege` 与 `SeDebugPrivilege`；若处于标准权限环境，仅降级受限内核清理项，界面与基础功能保持可用并清晰提示当前权限级别。
- **Task Scheduler 2.0 COM 自启**：直接通过 `ITaskService` / `ITaskFolder` 注册 XML 定义，并在 `LogonTrigger` 与 `Principal` 节点显式填入当前进程令牌 SID，不依赖外部 `schtasks.exe` 子进程，规避命令行闪烁与区域语言解析差异。
- **PanicGuard 与持久化电源崩溃恢复**：主入口与后台工作协程均挂载恢复钩子 `config.RunPanicGuard`，一旦发生未预期 panic，自动按顺序停止 `Governor` → 释放全部 `ExtGuard` 限额 → 全量回滚 `Ledger` 并记录堆栈日志；同时对写入 Windows 电源计划的持久化离电设置（DC 电源模式、关闭 CPU 睿频、最大处理器状态）在修改前原子落盘 `power_rollback.json`，即使遭遇强杀或断电，下次启动也会自动恢复原始系统设置。

---

[← 使用指南](GUIDE.md) · [开发与构建 →](DEVELOPMENT.md) · [返回主页](../README.md)
