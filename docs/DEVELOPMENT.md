# 开发与构建指南

本文档面向参与 Soide 开发、构建、图标资源维护与版本发布的贡献者。

## 目录

- [环境要求](#环境要求)
- [构建与运行](#构建与运行)
- [应用图标与嵌入式 PE 资源](#应用图标与嵌入式-pe-资源)
- [测试分布与真机验收边界](#测试分布与真机验收边界)
- [提交规范](#提交规范)
- [版本与更新日志流程](#版本与更新日志流程)

---

## 环境要求

- **操作系统**：Windows 10 / 11（`amd64`）
- **Go 工具链**：Go 1.27+（默认强制 `CGO_ENABLED=0`，无需 GCC / MinGW）
- **可选（仅在修改 `.ico` / `.rc` / `.manifest` 需重建 `.syso` 时需要）**：
  - Windows 10/11 SDK（含 `x64\rc.exe` 与 `Include\*\um` / `shared` 头文件）
  - Visual Studio Build Tools（含 `cvtres.exe`）
  - 仓库已随附预编译的 [`cmd/soide/soide_windows_amd64.syso`](../cmd/soide/soide_windows_amd64.syso) 与 [`go.sum`](../go.sum)，常规源码修改和编译不需要安装上述 C++ 工具。

---

## 构建与运行

仓库根目录提供一键构建脚本 [`build.ps1`](../build.ps1)，默认输出单文件二进制至 `dist\soide.exe`（`dist/` 已被 `.gitignore` 忽略）。

```powershell
# 标准发行构建（隐藏控制台黑框，自动在资源文件更新时重编 .syso）
powershell -ExecutionPolicy Bypass -File .\build.ps1

# 强制重新编译嵌入式 PE 资源（.ico + .manifest + .rc -> .syso）并构建
powershell -ExecutionPolicy Bypass -File .\build.ps1 -RebuildRes

# 保留控制台窗口构建（方便开发期直接查看实时标准输出）
powershell -ExecutionPolicy Bypass -File .\build.ps1 -Console

# 编译期注入自定义版本号（覆盖 internal/config/version.go 中的 AppVersion）
powershell -ExecutionPolicy Bypass -File .\build.ps1 -Version "0.2.0"
```

也可以直接运行 `go build`：

```powershell
$env:CGO_ENABLED = "0"
go build -buildvcs=false -trimpath -ldflags="-s -w -H=windowsgui" -o dist\soide.exe ./cmd/soide
```

> [!NOTE]
> `cvtres.exe` 生成的 COFF 目标文件默认将资源目录与数据拆分为 `.rsrc$01` 与 `.rsrc$02` 两个子节，而 Go 内置链接器期望单个合并的 `.rsrc` 节。[`build.ps1`](../build.ps1) 中的 `ConvertTo-GoRsrcSyso` 会自动合并两个子节并重定位 RVA 偏移，确保 Go 纯原生链接时正确嵌入图标、版本信息与 UAC 清单。

---

## 应用图标与嵌入式 PE 资源

Soide 的应用图标统一由以下链路维护，确保可执行文件、窗口任务栏、系统通知与界面内品牌标识完全一致：

1. **高分辨率源图**：[`resources/icon.png`](../resources/icon.png)（256×256 透明背景 PNG），由 [`resources/icon.go`](../resources/icon.go) 通过 `//go:embed` 编译进二进制，供窗口图标、系统通知、UI 品牌标志与 `README.md` 展示复用。
2. **多尺寸 Windows 图标**：[`cmd/soide/soide.ico`](../cmd/soide/soide.ico)（包含 `16 / 24 / 32 / 48 / 64 / 128 / 256` 七档尺寸；`≤64px` 采用 32-bit BGRA DIB + AND 掩码确保全版本兼容性，`128/256px` 采用 PNG 帧）。
3. **嵌入式 PE 资源对象**：[`cmd/soide/soide_windows_amd64.syso`](../cmd/soide/soide_windows_amd64.syso)，整合图标、[`soide.rc`](../cmd/soide/soide.rc) 版本信息与 [`soide.manifest`](../cmd/soide/soide.manifest)（PerMonitorV2 高 DPI + 管理员权限清单）。

### 更换或重新生成图标

```powershell
# 1. 从新的高分辨率透明背景 PNG 一键生成 resources/icon.png 与 7 档 cmd/soide/soide.ico
go run ./scripts/genicon.go -src path\to\new-icon.png

# 2. 重新编译 cmd/soide/soide_windows_amd64.syso 并输出 dist\soide.exe
powershell -ExecutionPolicy Bypass -File .\build.ps1 -RebuildRes
```

若仅需重新根据当前 `resources/icon.png` 生成 `cmd/soide/soide.ico`，直接运行 `go run ./scripts/genicon.go` 即可。

### 无头渲染导出文档截图

文档中 [`docs/images/`](images/) 下的 2× HiDPI 界面截图由 [`internal/ui/showcase_test.go`](../internal/ui/showcase_test.go) 中的无头软件渲染用例自动生成（常规 `go test` 默认跳过，不修改文档资产）。界面排版或文案更新后，可一键重新导出全套浅/深色截图：

```powershell
$env:CGO_ENABLED = "0"
$env:SOIDE_SHOWCASE_DIR = (Join-Path (Get-Location).Path "docs\images")
go test -v -count=1 -run "^TestExportDocsShowcase$" ./internal/ui
Remove-Item Env:SOIDE_SHOWCASE_DIR
```

---

## 测试分布与真机验收边界

运行全量静态检查与单元测试：

```powershell
$env:CGO_ENABLED = "0"
go vet ./...
go test -count=1 ./...
```

### 自动化单元测试覆盖

| 测试包 | 覆盖范围 |
| --- | --- |
| `internal/config` | 通配符匹配、配置归一化与损坏备份、原子保存重试、512 KB 滚动日志轮转与失败退避、CLI 参数解析与 `-version` 格式化、单实例锁与 PanicGuard 顺序 |
| `internal/winapi` | 只读 OS 查询冒烟、手动重置事件唤醒、托盘中键子类化与回调复用、Working Set 硬顶与恢复、CreateTime 防零/负值校验、Job Object Breakaway 标志、特权自检、音频缓存代际排序、电源回调无锁化、Task Scheduler XML 用户 SID 绑定 |
| `internal/engine` | 系统快照与 UTF-16 解码、9 项清理与反弹退避冷却、低内存防空转节流、物理控载/硬顶限额与多进程预算分配、WSL2 取消传播与 `wsl.exe` 错误码分类、Governor 启停与并发竞态 |
| `internal/ui` | 全量矢量 SVG 图标兼容性与 `menuIconFor` 栅格化、64×64 动态托盘数字渲染与阈值不倒挂、256×256 嵌入式应用图标校验、六大主视图与悬浮面板无头渲染、热键规范化与原子重绑、进程右键菜单目标绑定与异步操作并发保护 |

### 需人工真机验收的边界

- 管理员提权运行下，全部 9 项内核清理（含 `FlushFileBuffers` 卷级刷盘、修改页与全部待机列表）在真实桌面上的释放表现。
- 笔记本插电 / 离电 / 低电量 / 息屏切换时，电源叠加层、CPU 睿频、最大性能百分比与 60Hz 刷新率的实机切换与退出无损还原。
- 独占全屏与无边框全屏游戏、多音频输出设备（耳机/外放/麦克风）下的零打扰豁免与 UWP 前台识别。
- Task Scheduler 2.0 免 UAC 开机自启任务（`Soide_Autostart`）的实际注册、注销与重启后 `-minimized` 静默驻留托盘效果。
- 真实 WSL2 发行版运行与停止两种状态下，手动与自动缓存释放的回收效果与零冷启动保障。

---

## 提交规范

- 沿用简洁的 Conventional Commits 前缀：`feat:`、`fix:`、`refactor:`、`perf:`、`docs:`、`test:`、`chore:`，按需附加作用域（如 `fix(engine):`、`fix(ui):`、`fix(winapi):`、`fix(core):`）。
- 交付前请运行 `go vet ./...` 与 `go test -count=1 ./...`，核对 `git status` 确保未误提交 `dist/`、`config.json` 或 `*.log` 运行产物。
- 行为、CLI 参数、配置字段、清理策略或构建流程发生变化时，同步更新 `README.md`、`docs/` 对应章节及 [`changelog/unreleased/zh-CN.md`](../changelog/unreleased/zh-CN.md)。

---

## 版本与更新日志流程

仓库采用「单索引 + 分版本正文」的更新日志组织方式（根目录 [`CHANGELOG.md`](../CHANGELOG.md) 仅维护版本索引，各版本正文位于 `changelog/<version>/zh-CN.md`）：

- **日常开发**：在 [`changelog/unreleased/zh-CN.md`](../changelog/unreleased/zh-CN.md) 中按 `新增`、`变更`、`修复`、`性能与维护` 四个小节记录用户可感知的改动与关键边界调整；正文内链接以该文件所在目录为基准（例如 `../../docs/GUIDE.md`）。
- **准备正式版本**：
  1. 整理校对 `changelog/unreleased/zh-CN.md`，归档至 `changelog/<version>/zh-CN.md`（一级标题使用 `# <version> - YYYY-MM-DD`）。
  2. 在根目录 [`CHANGELOG.md`](../CHANGELOG.md) 的 `<!-- releases:start -->` 下方插入新版本入口，保留 `[Unreleased]` 入口并将 `changelog/unreleased/zh-CN.md` 重置为 `# Unreleased`。
  3. 同步更新 [`internal/config/version.go`](../internal/config/version.go) 的 `AppVersion`、[`cmd/soide/soide.rc`](../cmd/soide/soide.rc) 的 `FILEVERSION` / `PRODUCTVERSION` / `FileVersion` / `ProductVersion`、[`cmd/soide/soide.manifest`](../cmd/soide/soide.manifest) 的 `assemblyIdentity version` 以及 [`README.md`](../README.md) 中的版本徽章与更新日志链接。
  4. 执行 `powershell -ExecutionPolicy Bypass -File .\build.ps1 -RebuildRes`、`go vet ./...` 与 `go test -count=1 ./...` 全量验证通过后再提交发布与打 Tag。

> 普通功能开发与文档维护不自动升版或归档日志，仅在明确准备发版时执行上述归档步骤。

---

[← 使用指南](GUIDE.md) · [← 技术架构](ARCHITECTURE.md) · [返回主页](../README.md)
