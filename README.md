# VeilMem v0.1.0

面向 Windows 10 / 11 x64 的零 WebView 纯原生（`CGO_ENABLED=0` + [`egoist/mygo` `v0.11.0`](https://github.com/egoist/mygo) `package ui` Direct3D 11 / Mica）内存治理、离电深度省电与进程限额守护工具。

## 一键编译与启动

```powershell
# 1. 编译单文件 dist\veilmem.exe（自动内嵌图标、版本信息、管理员与 PerMonitorV2 清单）
powershell -ExecutionPolicy Bypass -File .\build.ps1
# 或直接用 Go 编译（仓库已包含预编译 .syso 资源与 go.sum，无需任何额外工具）：
go build -trimpath -ldflags="-s -w -H=windowsgui" -o dist\veilmem.exe ./cmd/veilmem

# 2. 启动云母原生控制台与 48x48 SDF 抗锯齿数字托盘
.\dist\veilmem.exe

# 3. 静默驻留托盘启动（不创建 D3D11 窗口；开机 COM 自启默认使用此参数）
.\dist\veilmem.exe -minimized

# 4. 终端命令行单次清理基准（自动挂载并重绑父终端标准流；加 -deep 可执行全 9 项深度清理）
.\dist\veilmem.exe -once
.\dist\veilmem.exe -once -deep

# 5. 无界面后台守护模式（Enter 手动收割，Ctrl+C 无损回滚退出）
.\dist\veilmem.exe -headless
```

## 核心特性与稳定性保障

1. **9 项可配置内存清理 + 快速/深度/单项三模式（全面对标 Mem Reduct v3.5.2+）**：支持在设置页或托盘菜单自由勾选后台进程工作集、系统工作集（内核）、系统文件缓存、修改的文件缓存（卷级 `FlushFileBuffers` 刷盘）、低优系统缓存、全部待机缓存、待写入内存页、注册表缓存与合并重复内存页；托盘菜单支持任意单项立即清理；概览与悬浮面板实时展示已提交内存（页面文件）与系统文件缓存。
2. **高自定义后台节能引擎（全面对标并增强 Energy Star X）**：支持「能源之星强力 / 均衡默认 / 温和保护」方案与独立微调——可选 `BelowNormal` 或 `IDLE` 调度优先级、可调高 CPU 保护门槛（`0%` 不限对标能源之星 X，或 `1%–50%` 保护后台编译）、可调后台定时巡检（HouseKeeping `10–300s`），并支持按进程树成组恢复与实时活动日志追踪。
3. **独立「名单管理」列表系统（白名单 / 黑名单 / 内存限额 / 内置保护）**：支持 `*` / `?` 通配符与实时匹配预览、单条规则启用/停用、备注、白黑名单一键互转、从运行中进程快选、一键导入常用预设包、剪贴板批量导入导出（兼容 Energy Star X 名单格式），以及黑名单「仅后台 0 秒限速 / 前台也保持节能」策略与内置保护逐项开关。
4. **原生 Windows 11 矢量托盘 + 亚克力悬浮面板 + 系统通知**：64×64 纯矢量数字托盘图标，支持自定义刷新间隔（1–30 秒，息屏零唤醒）与警告/危险标色阈值；窗口关闭驻留托盘时可选推送静音 Windows 系统通知反馈清理结果。
5. **全设备音频与全屏游戏零扰（`audio.go` / `ntdll.go` / `snapshot.go`）**：枚举全部活跃播放设备与麦克风采集会话，正确解析 UWP 前台应用；内置覆盖系统组件、常见中文输入法、用户态代理/VPN 与桌面虚拟机的默认白名单。
6. **进程内存限额与 WSL2 内存释放（`job.go` / `ext_guard.go`）**：支持为高占用进程设置提交内存上限，支持仅针对运行中的 WSL2 Linux 发行版一键释放缓存。
7. **免 UAC 开机自启与便携配置（`privilege_task.go` / `config.go` / `logger.go`）**：进程内 Task Scheduler 2.0 COM 自启；优先读写程序同目录 `config.json` 与滚动日志 `veilmem.log`，目录只读时自动回退至 `%APPDATA%\VeilMem`。
