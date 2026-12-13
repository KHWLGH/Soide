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
├── changelog/                 # 分版本更新日志正文（unreleased / 0.1.0 ...）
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
   - 所有界面状态（`activeTab`、配置编辑草稿、托盘与窗口对象操作）严格在 UI 线程读取或通过 `runOnUI` 派发修改；跨线程高频读取的当前激活标签页通过 `activeTabAtomic` 同步，托盘句柄访问受互斥锁保护。
   - 后台清理、WSL2 释放与计划任务开关全部在独立 goroutine 异步执行，完成后通过 `runOnUI` 回填最新遥测并触发窗口/悬浮面板重绘，不阻塞 D3D11 渲染。
2. **专用 WinEventHook 线程（`runtime.LockOSThread`）**：
   - 独立 OS 线程安装 `SetWinEventHook`（`EVENT_SYSTEM_FOREGROUND`）并运行轻量消息泵 `PumpMessageLoop`，实现**零轮询**前台窗口切换感知；退出时通过 `PostQuitToThread` 干净摘除钩子并退出线程。
3. **低内存内核事件监听线程**：
   - 通过 `CreateMemoryResourceNotification(LowMemoryResourceNotification)` 与手动重置停止事件 `WaitForTwoHandles` 阻塞等待；进入持续低内存时施加冷却节流，杜绝 CPU 空转。
4. **电源与显示状态回调解耦**：
   - `PowerSettingRegisterNotification` 回调仅在极短锁内更新电源/显示状态标志并向带缓冲的 `powerEvtCh` 投递合并唤醒信号，所有电源方案切换、进程快照与息屏/亮屏回滚均由独立的 `PowerEventLoop` 协程异步执行，彻底避免阻塞 Windows 电源回调线程或引发重入风险。
5. **优雅关闭与异步任务追踪**：
   - `Governor` 维护 `stopCtx` / `stopCancel`、`wg` 与 `asyncWG`。调用 `Stop()` 时立即取消 `stopCtx`（级联中止正在进行的异步 WSL2 `wsl.exe` 子进程与轮询）、唤醒低内存等待句柄、注销电源通知、等待所有协程退出，并按序释放限额与全量回滚账本。

---

## 核心治理管线与状态流转

```mermaid
flowchart TD
  TRIG["事件触发<br/>前台切换 / 定时巡检 / 阈值 / 定时 / ISLC / 手动 / 低内存"] --> SNAP["Snapshotter.Capture()<br/>NtQuerySystemInformation 单次系统快照"]
  SNAP --> FILTER["豁免与规则判定<br/>系统 · 内置白名单 · 用户白名单 · 前台树 · 活跃音频 · 全屏游戏"]
  FILTER -->|"后台节能染色"| LED["Ledger.DyeProcess()<br/>记录原始状态 → EcoQoS + Priority + MemoryPriority"]
  FILTER -->|"切回前台 / 退出"| RESTORE["Ledger.Restore*()<br/>按进程树或全量无损恢复原始状态"]
  FILTER -->|"内存收割"| REAP["Reaper.ReapAreas()<br/>用户工作集修剪 + 8 项内核清理命令"]
  REAP --> REB["反弹监测与退避冷却<br/>防止高频重新分配进程产生换页抖动"]
  SNAP -->|"限额巡检"| EXT["ExtGuard.EnforcePersistentCaps()<br/>物理控载 (WorkingSet + 88% 软剪) / 硬顶 (Job Object)"]
```

### 9 项清理与延迟分层

- **用户态工作集修剪（`working_sets`）**：基于单次 `NtQuerySystemInformation(SystemProcessInformation)` 快照筛选非豁免后台进程，排除反弹冷却期内进程，使用 `EmptyWorkingSet` / `SetProcessWorkingSetSizeEx` 温和释放。
- **内核态子系统清理**：按勾选组合依次调用 `MemoryEmptyWorkingSets`、`SetSystemFileCacheSize`、`FlushFileBuffers`（枚举固定磁盘卷）、`MemoryFlushModifiedList`、`MemoryPurgeLowPriorityStandbyList` / `MemoryPurgeStandbyList`、`NtSetSystemInformation(SystemRegistryReconciliationInformation)` 与 `MemoryCombinePhysicalPages`。
- **异步后置优化**：插电状态下的快速清理会将较耗时的注册表缓存清理与物理页合并放到可等待/可取消的异步后置阶段，保证主清理链路低延迟返回。

---

## 零扰保护与进程身份校验

为了防止误伤前台交互、媒体播放或因 PID 快速复用误操作新进程，Soide 在 `Snapshotter` 与 `winapi` 层建立多层防护：

- **PID + CreateTime 双因子身份验证**：每个进程以 `ProcKey{PID, CreateTime}` 标识；任何打开句柄施加染色、修剪或限额前，均通过 `OpenVerifiedProcess` / `VerifyProcessCreateTime` 核对进程创建时间，杜绝 PID 复用竞争。
- **UWP 前台真实进程解析**：当前台窗口为 `ApplicationFrameHost.exe` 时，通过枚举子窗口精确解析底层真实 UWP 应用进程，并将其完整进程树纳入前台豁免。
- **全设备 WASAPI 音频感知**：同时枚举所有活跃播放（Render）与采集（Capture）音频端点上的活动会话 PID，带递增代际缓存（避免旧异步探测覆盖新结果），防止音乐播放、会议通话或录音断流。
- **全屏独占/游戏检测**：通过 `SHQueryUserNotificationState` 与窗口边界判定全屏应用状态，游戏期间自动抑制高内存自动清理与激进修剪。
- **内置保护微白名单**：默认保护系统桌面与核心进程、显卡驱动辅助容器、主流中文输入法、用户态代理/VPN、常用外设与桌面工具及主流虚拟机进程，且支持用户在 UI 中按项精细覆盖。

---

## 进程内存限额引擎

`ExtGuard` 负责将持久化规则（支持精确进程名与 `*`/`?` 通配符）实时映射到运行中的进程集合：

1. **多进程预算分配（`ComputePerPIDBudgets`）**：
   - 当 `MemoryCapAggregateMultiProc` 为 `true`（默认）且规则命中多个同类进程（例如浏览器主进程与渲染进程）时，按各进程当前内存占比动态切分总限额，并为每个进程保留安全下限，确保整组进程合计占用贴合目标预算。
2. **默认「物理控载」模式（`working_set`）**：
   - 通过 `SetProcessWorkingSetSizeEx` 写入物理工作集硬顶上限，并记录目标进程原始配额（`origMin` / `origMax` / `origFlags`）以便解除规则或退出时精确还原。
   - 巡检时若某受控进程私有工作集达到限额的 **88%**（`IsNearCap`），主动触发一次软工作集修剪，将冷页平稳置换至页面文件而不引发目标进程 OOM 崩溃。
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
