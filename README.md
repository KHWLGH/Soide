<div align="center">
  <img src="resources/icon.png" width="88" alt="Soide 图标" />

  <h1>Soide</h1>

  <p>
    <strong>削いで、</strong> · <code>so-i-de</code><br />
    面向 Windows 10 / 11 x64 的零 WebView 纯原生内存治理、离电深度省电与进程限额守护工具
  </p>

  <p>
    <a href="docs/DEVELOPMENT.md"><img src="https://img.shields.io/badge/Go-1.27%2B%20(CGO__ENABLED%3D0)-00ADD8?style=flat-square&labelColor=1E293B&logo=go&logoColor=white" alt="Go 1.27+ Pure Go" /></a>
    <a href="https://github.com/egoist/mygo"><img src="https://img.shields.io/badge/UI-egoist%2Fmygo-0EA5E9?style=flat-square&labelColor=1E293B" alt="egoist/mygo" /></a>
    <a href="#技术栈与架构概览"><img src="https://img.shields.io/badge/Render-Direct3D%2011%20%C2%B7%20Mica-38BDF8?style=flat-square&labelColor=1E293B" alt="Direct3D 11 Mica" /></a>
    <a href="docs/ARCHITECTURE.md"><img src="https://img.shields.io/badge/WinAPI-Win32%20%C2%B7%20NTDLL%20%C2%B7%20COM-6366F1?style=flat-square&labelColor=1E293B" alt="Win32 NTDLL COM" /></a>
    <br />
    <a href="#快速开始"><img src="https://img.shields.io/badge/platform-Windows%2010%20%7C%2011%20x64-0078D4?style=flat-square&labelColor=1E293B" alt="Platform Windows 10/11 x64" /></a>
    <a href="CHANGELOG.md"><img src="https://img.shields.io/badge/version-v0.1.0-0D9488?style=flat-square&labelColor=1E293B" alt="Version v0.1.0" /></a>
    <a href="LICENSE"><img src="https://img.shields.io/badge/license-MPL--2.0-F97316?style=flat-square&labelColor=1E293B" alt="License MPL-2.0" /></a>
    <a href="https://github.com/KHWLGH/Soide/stargazers"><img src="https://img.shields.io/github/stars/KHWLGH/Soide?style=flat-square&labelColor=1E293B&color=EAB308&logo=github" alt="GitHub Stars" /></a>
    <a href="https://github.com/KHWLGH/Soide/releases"><img src="https://img.shields.io/github/downloads/KHWLGH/Soide/total?style=flat-square&labelColor=1E293B&color=10B981&label=downloads" alt="GitHub Downloads" /></a>
    <a href="https://github.com/KHWLGH/Soide/issues"><img src="https://img.shields.io/github/issues/KHWLGH/Soide?style=flat-square&labelColor=1E293B&color=3B82F6&label=issues" alt="GitHub Issues" /></a>
    <a href="https://github.com/KHWLGH/Soide/commits/main"><img src="https://img.shields.io/github/last-commit/KHWLGH/Soide?style=flat-square&labelColor=1E293B&color=8B5CF6&label=last%20commit" alt="GitHub Last Commit" /></a>
  </p>

  <p>
    <a href="#界面预览">界面预览</a> ·
    <a href="#核心功能">核心功能</a> ·
    <a href="#技术栈与架构概览">技术架构</a> ·
    <a href="#快速开始">快速开始</a> ·
    <a href="#文档导航">文档导航</a> ·
    <a href="CHANGELOG.md">更新日志</a>
  </p>
</div>

---

## 项目简介

**Soide** 是一款面向 Windows 10 / 11 x64 的纯原生系统资源治理工具，基于 **Go（`CGO_ENABLED=0`）** 与 [`egoist/mygo`](https://github.com/egoist/mygo) Direct3D 11 / Mica 引擎构建，不依赖 WebView、Electron 或外部运行库，单文件体积约 **13 MB**。

它将 **9 项内核级内存清理**、**事件驱动后台 EcoQoS 节能与离电深省**、**无 OOM 物理内存控载限额** 与 **WSL2 页缓存按需释放** 整合在同一轻量守护进程中。在持续削减冗余占用与后台发热的同时，通过全屏游戏检测、全设备音视频感知、前台进程树保护与内置微白名单保持前台零打扰，并在退出或异常恢复时执行全量无损回滚。

> [!NOTE]
> 默认便携运行：优先读写程序同目录的 `config.json` 与滚动日志 `soide.log`；当安装目录只读时自动回退至 `%APPDATA%\Soide`。

## 界面预览

> 以下截图由项目内置的 `egoist/mygo` 无头软件渲染引擎以 2× HiDPI 导出（实际在 Windows 11 桌面运行时主窗口与托盘面板会叠加原生 Mica / 亚克力透明材质）。

<table>
  <tr>
    <td width="50%" align="center">
      <img src="docs/images/overview.png" alt="Soide 主控台 · 概览（浅色模式）" /><br />
      <sub><strong>概览（浅色模式）</strong> · 实时内存趋势、P0–P7 待机分布与 WSL2 释放</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/images/overview-dark.png" alt="Soide 主控台 · 概览（深色模式）" /><br />
      <sub><strong>概览（深色模式）</strong> · 自适应 Windows 深浅外观与快捷电源切换</sub>
    </td>
  </tr>
  <tr>
    <td width="50%" align="center">
      <img src="docs/images/process.png" alt="Soide 进程管理与节能状态" /><br />
      <sub><strong>进程监控</strong> · 前台 / 音频 / 黑白名单 / 节能状态与物理控载告警</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/images/rules-caps.png" alt="Soide 物理控载内存限额" /><br />
      <sub><strong>物理控载限额</strong> · 无 OOM 工作集上限与多进程合计预算</sub>
    </td>
  </tr>
  <tr>
    <td width="50%" align="center">
      <img src="docs/images/preset-center.png" alt="Soide 规则预设中心" /><br />
      <sub><strong>规则预设中心</strong> · 16 套场景预设包与本机运行进程智能筛选</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/images/tray-flyout.png" width="46%" alt="Soide 托盘悬浮面板（浅色）" />&nbsp;
      <img src="docs/images/tray-flyout-dark.png" width="46%" alt="Soide 托盘悬浮面板（深色）" /><br />
      <sub><strong>托盘快捷悬浮面板</strong> · 电量功耗读数、电源模式、一键清理与内存前三</sub>
    </td>
  </tr>
</table>

> 更多界面截图（名单管理、实时活动日志、设置与关于页）见 [使用指南](docs/GUIDE.md#界面导览与系统托盘)。

## 核心功能

<table>
  <tr>
    <td width="50%" valign="top">
      <strong>🧹 9 项内存清理与三模式收割</strong><br /><br />
      提供快速清理、全 9 项深度清理与托盘单项立即清理，覆盖后台工作集、系统工作集、系统文件缓存、修改的文件缓存（卷级刷盘）、低优/全部待机缓存、待写入页、注册表缓存与合并重复页；支持高内存阈值触发、定时清理与 ISLC 待机缓存膨胀守护。
    </td>
    <td width="50%" valign="top">
      <strong>🍃 事件驱动后台节能与离电深省</strong><br /><br />
      通过 WinEvent 钩子零轮询追踪前台切换，对后台非豁免进程按宽限期施加 EcoQoS、调度优先级与内存优先级三层染色。内置「能源之星强力 / 均衡默认 / 后台保护」三套方案，离电时可选自动切换能效模式、关闭 CPU 睿频、限制最大处理器性能、降 60Hz 与息屏节能。
    </td>
  </tr>
  <tr>
    <td width="50%" valign="top">
      <strong>🛡️ 独立名单管理与全场景零扰</strong><br /><br />
      独立维护白名单、黑名单、进程内存限额与内置微白名单逐项开关，支持 <code>*</code> / <code>?</code> 通配符、实时匹配预览、16 套场景预设包与剪贴板批量导入导出。自动枚举全设备播放/录音会话与全屏游戏，正确识别 UWP 前台应用与进程树。
    </td>
    <td width="50%" valign="top">
      <strong>🔒 物理控载限额与 WSL2 释放</strong><br /><br />
      默认采用无 OOM 崩溃的「物理控载」模式（Working Set 硬顶 + 达 88% 自动软回收 + 多进程总限额按比例分配），按需可切换至 Job Object 虚拟提交「严格硬顶」；支持仅对运行中的 WSL2 发行版主动释放 Linux 页缓存并紧缩 Hyper-V 内存气泡。
    </td>
  </tr>
  <tr>
    <td width="50%" valign="top">
      <strong>📊 原生 Mica 控制台与 64×64 矢量托盘</strong><br /><br />
      Direct3D 11 / Windows 11 Mica 原生主窗提供概览、进程、名单、日志、设置与关于六大视图；托盘区实时渲染 64×64 抗锯齿数字百分比与压力条，支持自定义刷新间隔与警告/危险色阈值、息屏零唤醒、亚克力悬浮面板、全局热键与静音系统通知。
    </td>
    <td width="50%" valign="top">
      <strong>⚡ 免 UAC 开机自启与无损回滚</strong><br /><br />
      通过进程内 Task Scheduler 2.0 COM 接口注册绑定当前用户 SID 的免 UAC 开机自启任务。所有被调优的进程优先级、电源模式、屏幕刷新率与限额均记入回滚账本，退出或触发 PanicGuard 时自动还原。
    </td>
  </tr>
</table>

## 技术栈与架构概览

```mermaid
flowchart LR
  EVT["WinEvent 前台钩子 · 电源回调<br/>低内存内核事件 · 托盘与全局热键"] --> GOV["Governor 调度核心<br/>状态机 · 定时巡检 · 优雅取消"]
  GOV --> SNAP["Snapshotter 系统快照<br/>NT 进程树 · 音频会话 · 全屏检测"]
  SNAP --> REAP["Reaper 内存收割机<br/>9 项内核清理 · 反弹退避冷却"]
  SNAP --> LED["Ledger 无损回滚账本<br/>EcoQoS / 优先级 / 离电配置还原"]
  SNAP --> EXT["ExtGuard 扩展守护<br/>物理控载 / Job 硬顶 · WSL2 释放"]
  GOV <--> UI["MyGo D3D11 / Mica 原生界面<br/>主控台 · 64×64 矢量托盘 · 悬浮面板"]
  REAP & LED & EXT --> WIN["Win32 / NTDLL / COM 零 CGO 层"]
```

| 技术层 | 选型 | 说明 |
| --- | --- | --- |
| 核心语言与构建 | Go 1.27+（`CGO_ENABLED=0`） | 零 C/C++ 工具链依赖编译单文件 `soide.exe`，内嵌多尺寸图标、版本信息与管理员/PerMonitorV2 清单 |
| 界面与渲染 | [`egoist/mygo`](https://github.com/egoist/mygo) `v0.11.0` | 原生 Direct3D 11 / Windows 11 Mica 与亚克力渲染，无 WebView 进程常驻开销 |
| 系统与内核集成 | 纯 Go `syscall` + COM vtable | 直接调用 `ntdll`、`kernel32`、`powrprof`、WASAPI、Job Object 与 Task Scheduler 2.0 COM |
| 持久化与日志 | 原子 JSON + 512 KB 滚动日志 | 临时文件落盘 + 重试重命名防损坏（损坏自动备份 `.corrupt`）；`soide.log` + `.old` 总占用 ≤ 1 MB |

完整模块分层、并发模型与内核调用边界见 [技术架构](docs/ARCHITECTURE.md)。

## 快速开始

### 从源码构建

**环境要求：** Windows 10 / 11 (x64) · Go 1.27+（仓库已内嵌预编译 `.syso` 资源与 `go.sum`，常规编译无需 Visual Studio 或 Windows SDK）

```powershell
# 推荐：一键编译单文件 dist\soide.exe（变更图标/清单/rc 时会自动或加 -RebuildRes 重建 .syso）
powershell -ExecutionPolicy Bypass -File .\build.ps1

# 或直接使用 Go 编译
go build -trimpath -ldflags="-s -w -H=windowsgui" -o dist\soide.exe ./cmd/soide
```

### 常用启动方式

```powershell
# 启动 Mica 原生控制台与 64×64 动态矢量数字托盘
.\dist\soide.exe

# 静默驻留托盘启动（不创建主窗口；免 UAC 开机自启默认使用此参数）
.\dist\soide.exe -minimized

# 命令行单次清理基准（自动挂载父终端输出；附加 -deep 执行全 9 项深度清理）
.\dist\soide.exe -once
.\dist\soide.exe -once -deep

# 无界面后台守护模式（Enter 手动收割，Ctrl+C 无损回滚退出）
.\dist\soide.exe -headless

# 输出版本与平台架构
.\dist\soide.exe -version
```

> [!TIP]
> 完整命令行参数（如 `-keep-dye`、`-exclude`、`-wait-pid`）、9 项清理说明与全部设置项详解，见 [使用指南](docs/GUIDE.md)。

## 文档导航

| 文档 | 内容覆盖 |
| --- | --- |
| [使用指南](docs/GUIDE.md) | 命令行参数、六大视图与托盘悬浮面板、9 项清理与三模式、节能方案、名单与限额、热键及故障排查 |
| [技术架构](docs/ARCHITECTURE.md) | 目录与模块划分、事件驱动并发模型、内存收割与退避冷却、物理控载引擎、零扰保护及零 CGO 系统边界 |
| [开发与构建](docs/DEVELOPMENT.md) | 环境准备、`build.ps1` 与 PE `.syso` 原理、应用图标更新脚本、测试分布与发版更新日志流程 |
| [更新日志](CHANGELOG.md) | 版本发布索引与各版本变更正文（[Unreleased](changelog/unreleased/zh-CN.md) · [0.1.0](changelog/0.1.0/zh-CN.md)） |

## 开源协议

本项目基于 [Mozilla Public License 2.0 (MPL-2.0)](LICENSE) 开源发布：允许自由使用、分发与集成，但对原有源码文件所作的修改在对外分发时需继续以 MPL-2.0 公开对应源文件。

## 致谢

- **命名灵感**：源自 r-906 的歌曲 *《削いで、》*。
- **底层与开源组件**：[Go](https://go.dev/)（BSD-3-Clause）· [`egoist/mygo`](https://github.com/egoist/mygo)（MIT）· [Lucide Icons](https://lucide.dev/)（ISC）
