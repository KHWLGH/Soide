# Unreleased

## 新增

- **项目正式定名为 Soide 并启用全新品牌图标**：模块路径、可执行产物（`dist\soide.exe`）、嵌入式 PE 资源（`cmd/soide/soide.ico` / `soide.manifest` / `soide.rc` / `soide_windows_amd64.syso`）、单实例互斥锁、计划任务名称、配置回退目录（`%APPDATA%\Soide`）与日志文件名（`soide.log`）全面统一为 **Soide**；引入高分辨率 `resources/icon.png`、7 档尺寸 `.ico` 与纯 Go 图标生成脚本 [`scripts/genicon.go`](../../scripts/genicon.go)，窗口、通知与界面内品牌标识全部切换为新图标。
- **集中化版本信息与 `-version` 命令行参数**：新增 [`internal/config/version.go`](../../internal/config/version.go) 统一维护 `config.AppVersion`，支持命令行 `-version` 输出版本与架构，并在 [`build.ps1`](../../build.ps1) 中支持 `-Version` 编译期注入。
- **物理控载内存限额引擎与「关于」页面**：重构进程内存限额机制，默认采用无 OOM 崩溃风险的「物理控载（Working Set）」模式（达到限额 88% 自动软回收，支持多进程应用总限额按比例聚合分配），保留 Job Object 虚拟提交「严格硬顶」模式供按需切换；主窗口新增独立的「关于」页面，支持一键检查 GitHub Releases 更新、直达仓库主页与点亮 Star、一键复制环境诊断信息及快捷打开配置与日志目录（[使用指南](../../docs/GUIDE.md#进程内存限额物理控载-vs-严格硬顶)）。
- **结构化文档、开源协议与更新日志体系**：采用 [MPL-2.0](../../LICENSE) 开源协议（同步展示于「关于」页与 PE 版本信息）；拆分撰写 [使用指南](../../docs/GUIDE.md)、[技术架构](../../docs/ARCHITECTURE.md)、[开发与构建指南](../../docs/DEVELOPMENT.md) 与版本索引 [`CHANGELOG.md`](../../CHANGELOG.md)，在 [`README.md`](../../README.md) 与使用指南中补充 2× HiDPI 无头界面预览截图，并记录命名灵感来源（r-906《削いで、》）。

## 变更

- **统一构建输出目录、PE 符号表与精简「关于」视图**：[`build.ps1`](../../build.ps1) 默认将编译产物输出至 `dist\soide.exe`（与源码根隔离），构建参数改为 `-w`（保留 PE COFF 符号表与 Git VCS 构建元信息）并在 `soide.rc` 补充项目仓库 `Comments` 元数据，降低安全软件启发式误报；特权启用流程由未公开的 `ntdll!RtlAdjustPrivilege` 切换为标准公开 `advapi32.dll` API（`OpenProcessToken` + `LookupPrivilegeValueW` + `AdjustTokenPrivileges`）；精简「关于」页卡片排版，展示核心版本、运行时、内存与路径信息。
- **免 UAC 开机自启任务绑定当前用户 SID**：Task Scheduler 2.0 XML 在 `LogonTrigger` 与 `Principal` 中显式写入当前进程令牌的用户 SID，避免多用户环境下触发或权限归属歧义。

## 修复

- **引擎核心与 WSL2 生命周期加固**：
  - 修复 `CommitBytes` 统计按页大小误放大 4096 倍的问题、低内存事件监听在持续低内存状态下的 CPU 空转问题，以及多处并发与退出生命周期竞态。
  - 新增持久化离电电源设置崩溃恢复账本（`power_rollback.json`）：修改 DC 电源模式、CPU 睿频与最大处理器状态前原子落盘原始值，遭遇强杀或断电后下次启动自动无损恢复（权限不足时保留基线供下次提权启动续恢复）。
  - 将 `handlePowerBroadcast` 从 Windows 电源回调线程彻底解耦至独立 `PowerEventLoop` 协程，避免在系统电源广播回调中执行阻塞或重型系统调用。
  - 为异步 WSL2 缓存释放接入 `stopCtx` 取消传播与 `asyncWG` 等待追踪，补充 `WSL_UTF8=1` 与 `wsl.exe --list --running` 错误码精细分类；改用 `syscall.UTF16ToString` 修复非 ASCII UTF-16 进程名代理对解码。
- **WinAPI 系统集成修复**：修复电源通知回调潜在死锁、特权启用校验、Job Object 静默 Breakaway 标志、托盘中键钩子回调复用与 PID + CreateTime 防复用验证缺陷。
- **配置、日志与单实例核心加固**：修复配置原子保存重试、损坏自动备份 `.corrupt`、512 KB 滚动日志轮转失败退避与截断兜底、CLI 参数解析与父终端挂载顺序，以及 GUI 与 `-headless` 双模式单实例互斥锁（GUI 遇 `-headless` 冲突时写入 `soide.log` 并弹出原生提示框）；修复全局快捷键清空后被错误还原为默认值的问题。
- **UI 交互与并发健壮性修复**：修复进程右键菜单目标绑定、退出托盘资源清理、全局热键重绑原子性与禁用持久化、托盘句柄访问加锁、异步 WSL2 释放与自启开关并发重置边界、悬浮面板刷新倒计时计算、高刷新响应度及无头 UI 测试线程并发竞态。

## 性能与维护

- 大幅扩充 `internal/config`、`internal/winapi`、`internal/engine` 与 `internal/ui` 四个核心包的单元测试覆盖，覆盖配置持久化、滚动日志、CLI 解析、WinAPI 边界、内存收割/限额/WSL2 错误分类、无头多视图 UI 渲染及图标校验。
