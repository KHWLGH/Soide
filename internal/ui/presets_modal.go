//go:build windows && amd64

package ui

import (
	"fmt"
	"strings"
	"veilmem/internal/config"

	"github.com/egoist/mygo/ui"
)

type presetRuleEntry struct {
	Pattern     string
	Label       string // Human-readable app/component description
	DefaultCapM int    // Recommended commit cap MB (used in memory-cap presets)
}

type presetCategory struct {
	ID      string
	Name    string
	Desc    string
	Note    string
	Entries []presetRuleEntry
}

// Curated, research-backed Windows 11 preset libraries covering Energy Star X, Process Lasso,
// and real-world Chinese & international desktop workloads.
var whitelistPresetCatalog = []presetCategory{
	{
		ID:   "wl_dev",
		Name: "开发与编译构建",
		Desc: "避免后台编译、打包与代码索引被降速",
		Note: "开发编译",
		Entries: []presetRuleEntry{
			{Pattern: "code.exe", Label: "Visual Studio Code"},
			{Pattern: "devenv.exe", Label: "Visual Studio"},
			{Pattern: "idea64.exe", Label: "IntelliJ IDEA / JetBrains IDE"},
			{Pattern: "go.exe", Label: "Go 编译器"},
			{Pattern: "rustc.exe", Label: "Rust 编译器"},
			{Pattern: "cargo.exe", Label: "Rust Cargo 构建工具"},
			{Pattern: "cl.exe", Label: "MSVC C/C++ 编译器"},
			{Pattern: "msbuild.exe", Label: "MSBuild 构建引擎"},
			{Pattern: "cmake.exe", Label: "CMake 构建工具"},
			{Pattern: "ninja.exe", Label: "Ninja 构建工具"},
			{Pattern: "node.exe", Label: "Node.js 运行时"},
			{Pattern: "python*.exe", Label: "Python 解释器"},
			{Pattern: "dotnet.exe", Label: ".NET 构建与运行时"},
			{Pattern: "java.exe", Label: "Java / Gradle 进程"},
		},
	},
	{
		ID:   "wl_audio",
		Name: "专业音频与语音调音",
		Desc: "防止录音、宿主软件或声卡驱动出现爆音与断流",
		Note: "专业音频",
		Entries: []presetRuleEntry{
			{Pattern: "ableton*.exe", Label: "Ableton Live"},
			{Pattern: "fl64.exe", Label: "FL Studio"},
			{Pattern: "cubase*.exe", Label: "Cubase"},
			{Pattern: "reaper.exe", Label: "REAPER 音频宿主"},
			{Pattern: "studio one.exe", Label: "Studio One"},
			{Pattern: "audition.exe", Label: "Adobe Audition"},
			{Pattern: "voicemeeter*.exe", Label: "VoiceMeeter 虚拟调音台"},
			{Pattern: "nvidia broadcast.exe", Label: "NVIDIA Broadcast 降噪"},
			{Pattern: "sonar*.exe", Label: "SteelSeries Sonar 音频"},
		},
	},
	{
		ID:   "wl_media",
		Name: "直播录屏与视频剪辑",
		Desc: "避免直播推流丢帧、渲染导出中断或卡顿",
		Note: "创作渲染",
		Entries: []presetRuleEntry{
			{Pattern: "obs64.exe", Label: "OBS Studio 录屏推流"},
			{Pattern: "streamlabs*.exe", Label: "Streamlabs 直播"},
			{Pattern: "ffmpeg.exe", Label: "FFmpeg 音视频转码"},
			{Pattern: "handbrake*.exe", Label: "HandBrake 视频压制"},
			{Pattern: "blender.exe", Label: "Blender 三维渲染"},
			{Pattern: "resolve.exe", Label: "DaVinci Resolve 达芬奇"},
			{Pattern: "adobe premiere pro.exe", Label: "Adobe Premiere Pro"},
			{Pattern: "afterfx.exe", Label: "Adobe After Effects"},
			{Pattern: "jianyingpro.exe", Label: "剪映专业版"},
			{Pattern: "capcut.exe", Label: "CapCut 视频剪辑"},
		},
	},
	{
		ID:   "wl_gaming",
		Name: "游戏语音、加速器与平台",
		Desc: "保持联机语音清晰与游戏启动器、网络加速稳定",
		Note: "游戏辅助",
		Entries: []presetRuleEntry{
			{Pattern: "discord.exe", Label: "Discord 语音"},
			{Pattern: "kook.exe", Label: "KOOK 开黑啦语音"},
			{Pattern: "oopz.exe", Label: "Oopz 语音"},
			{Pattern: "ts3client*.exe", Label: "TeamSpeak 语音"},
			{Pattern: "steam.exe", Label: "Steam 客户端"},
			{Pattern: "steamwebhelper.exe", Label: "Steam 内置组件"},
			{Pattern: "epicgameslauncher.exe", Label: "Epic 游戏平台"},
			{Pattern: "battle.net.exe", Label: "战网客户端"},
			{Pattern: "wegame.exe", Label: "WeGame 平台"},
			{Pattern: "uu*.exe", Label: "网易 UU 加速器"},
			{Pattern: "leigod*.exe", Label: "雷神加速器"},
		},
	},
	{
		ID:   "wl_remote",
		Name: "远程桌面与串流投屏",
		Desc: "保证远控画面流畅、降低操作延迟",
		Note: "远程串流",
		Entries: []presetRuleEntry{
			{Pattern: "parsec*.exe", Label: "Parsec 低延迟串流"},
			{Pattern: "sunshine.exe", Label: "Sunshine 串流服务端"},
			{Pattern: "moonlight.exe", Label: "Moonlight 串流客户端"},
			{Pattern: "rustdesk.exe", Label: "RustDesk 远程桌面"},
			{Pattern: "todesk*.exe", Label: "ToDesk 远程控制"},
			{Pattern: "sunlogin*.exe", Label: "向日葵远程控制"},
			{Pattern: "mstsc.exe", Label: "Windows 远程桌面"},
			{Pattern: "scrcpy.exe", Label: "scrcpy 安卓投屏"},
		},
	},
	{
		ID:   "wl_periph",
		Name: "外设驱动与桌面美化",
		Desc: "防止鼠标回报率掉帧、宏按键失灵或壁纸卡顿",
		Note: "外设美化",
		Entries: []presetRuleEntry{
			{Pattern: "lghub*.exe", Label: "罗技 G HUB 全套进程"},
			{Pattern: "logioptionsplus*.exe", Label: "罗技 Options+ 全套进程"},
			{Pattern: "razer*.exe", Label: "雷蛇驱动组件"},
			{Pattern: "icue*.exe", Label: "海盗船 iCUE 驱动"},
			{Pattern: "steelseries*.exe", Label: "赛睿 GG 外设驱动"},
			{Pattern: "wallpaper*.exe", Label: "Wallpaper Engine 动态壁纸"},
			{Pattern: "translucenttb.exe", Label: "TranslucentTB 透明任务栏"},
		},
	},
	{
		ID:   "wl_download",
		Name: "下载工具与本地服务",
		Desc: "保护后台高速下载与本地 AI/数据库服务不被限速",
		Note: "下载服务",
		Entries: []presetRuleEntry{
			{Pattern: "qbittorrent.exe", Label: "qBittorrent 下载"},
			{Pattern: "aria2c.exe", Label: "Aria2 下载引擎"},
			{Pattern: "motrix.exe", Label: "Motrix 下载器"},
			{Pattern: "idman.exe", Label: "IDM 下载器"},
			{Pattern: "fdm.exe", Label: "Free Download Manager"},
			{Pattern: "ollama*.exe", Label: "Ollama 本地大模型"},
			{Pattern: "mysqld.exe", Label: "MySQL 本地数据库"},
			{Pattern: "postgres.exe", Label: "PostgreSQL 本地数据库"},
		},
	},
}

var blacklistPresetCatalog = []presetCategory{
	{
		ID:   "bl_updater",
		Name: "后台自动更新与遥测",
		Desc: "压制常驻静默更新器和诊断遥测进程，降低空转耗电",
		Note: "后台更新",
		Entries: []presetRuleEntry{
			{Pattern: "*updater*.exe", Label: "通用后台更新程序（通配符）"},
			{Pattern: "*update*.exe", Label: "各类自动更新进程（通配符）"},
			{Pattern: "googlecrashhandler*.exe", Label: "Google 崩溃上报服务"},
			{Pattern: "edgeupdate*.exe", Label: "Edge 自动更新服务"},
			{Pattern: "adobeipcbroker.exe", Label: "Adobe 后台通信代理"},
			{Pattern: "ccxprocess.exe", Label: "Adobe Creative Cloud 后台"},
			{Pattern: "adobearm*.exe", Label: "Adobe Reader 更新程序"},
			{Pattern: "compattelrunner.exe", Label: "Windows 兼容性遥测扫描"},
		},
	},
	{
		ID:   "bl_im",
		Name: "即时通讯与办公客户端",
		Desc: "切到后台立即进入节能状态，减少驻留耗电与发热",
		Note: "后台通讯",
		Entries: []presetRuleEntry{
			{Pattern: "wechat*.exe", Label: "微信客户端"},
			{Pattern: "weixin*.exe", Label: "新版微信客户端"},
			{Pattern: "qq*.exe", Label: "QQ 客户端"},
			{Pattern: "tim.exe", Label: "TIM 办公版"},
			{Pattern: "dingtalk*.exe", Label: "钉钉客户端"},
			{Pattern: "feishu*.exe", Label: "飞书客户端"},
			{Pattern: "wxwork*.exe", Label: "企业微信"},
			{Pattern: "slack.exe", Label: "Slack 客户端"},
			{Pattern: "ms-teams.exe", Label: "Microsoft Teams"},
			{Pattern: "telegram.exe", Label: "Telegram 客户端"},
		},
	},
	{
		ID:   "bl_cloud",
		Name: "云盘与文件同步工具",
		Desc: "限制网盘在后台扫描、同步与校验时的 CPU 抢占",
		Note: "云盘同步",
		Entries: []presetRuleEntry{
			{Pattern: "onedrive.exe", Label: "Microsoft OneDrive"},
			{Pattern: "baidunetdisk*.exe", Label: "百度网盘客户端"},
			{Pattern: "aliyundrive*.exe", Label: "阿里云盘客户端"},
			{Pattern: "quarkclouddrive*.exe", Label: "夸克网盘客户端"},
			{Pattern: "nutstore*.exe", Label: "坚果云同步"},
			{Pattern: "dropbox*.exe", Label: "Dropbox 同步"},
			{Pattern: "syncthing.exe", Label: "Syncthing 同步"},
		},
	},
	{
		ID:   "bl_browser",
		Name: "浏览器与内嵌网页容器",
		Desc: "防止后台大量标签页和广告脚本持续唤醒 CPU",
		Note: "浏览器节能",
		Entries: []presetRuleEntry{
			{Pattern: "msedge.exe", Label: "Microsoft Edge 浏览器"},
			{Pattern: "msedgewebview2.exe", Label: "WebView2 网页容器"},
			{Pattern: "chrome.exe", Label: "Google Chrome 浏览器"},
			{Pattern: "brave.exe", Label: "Brave 浏览器"},
			{Pattern: "firefox.exe", Label: "Mozilla Firefox 浏览器"},
			{Pattern: "electron.exe", Label: "通用 Electron 应用"},
		},
	},
	{
		ID:   "bl_oem",
		Name: "厂商控制中心与灯效组件",
		Desc: "压制常驻监控、RGB 灯效与厂商自带服务后台开销",
		Note: "厂商后台",
		Entries: []presetRuleEntry{
			{Pattern: "armourycrate*.exe", Label: "华硕奥创中心组件"},
			{Pattern: "lightingservice.exe", Label: "华硕神光同步服务"},
			{Pattern: "nzxt cam*.exe", Label: "NZXT CAM 监控"},
			{Pattern: "mysticlight*.exe", Label: "微星炫光灯效"},
			{Pattern: "wpscloudsvr.exe", Label: "WPS 云服务常驻进程"},
			{Pattern: "wpscenter.exe", Label: "WPS 后台中心"},
		},
	},
	{
		ID:   "bl_media_bg",
		Name: "影音与下载常驻助手",
		Desc: "限制退出主界面后仍留在后台做 P2P 上传或推送的助手",
		Note: "常驻助手",
		Entries: []presetRuleEntry{
			{Pattern: "thunder*.exe", Label: "迅雷下载及后台组件"},
			{Pattern: "xldownload*.exe", Label: "迅雷下载引擎"},
			{Pattern: "qqlive*.exe", Label: "腾讯视频客户端"},
			{Pattern: "iqiyi*.exe", Label: "爱奇艺客户端"},
			{Pattern: "bilibili*.exe", Label: "哔哩哔哩桌面端"},
			{Pattern: "cloudmusic.exe", Label: "网易云音乐（播放时音频自动豁免）"},
		},
	},
}

var capPresetCatalog = []presetCategory{
	{
		ID:   "cap_browser",
		Name: "浏览器单进程内存防爆",
		Desc: "防止单个异常标签页或扩展发生内存泄漏吃光物理内存",
		Entries: []presetRuleEntry{
			{Pattern: "chrome.exe", Label: "Chrome 渲染/扩展进程", DefaultCapM: 2048},
			{Pattern: "msedge.exe", Label: "Edge 渲染/扩展进程", DefaultCapM: 2048},
			{Pattern: "firefox.exe", Label: "Firefox 内容进程", DefaultCapM: 2048},
			{Pattern: "msedgewebview2.exe", Label: "WebView2 嵌入组件", DefaultCapM: 1024},
		},
	},
	{
		ID:   "cap_electron",
		Name: "办公与聊天客户端限额",
		Desc: "限制长驻 Electron 应用无限制膨胀，接近 88% 自动软回收",
		Entries: []presetRuleEntry{
			{Pattern: "wechat.exe", Label: "微信主进程", DefaultCapM: 1536},
			{Pattern: "qq.exe", Label: "QQ 主进程", DefaultCapM: 1536},
			{Pattern: "feishu.exe", Label: "飞书进程", DefaultCapM: 1024},
			{Pattern: "dingtalk.exe", Label: "钉钉进程", DefaultCapM: 1024},
			{Pattern: "slack.exe", Label: "Slack 进程", DefaultCapM: 1024},
			{Pattern: "ms-teams.exe", Label: "Microsoft Teams", DefaultCapM: 1024},
			{Pattern: "code.exe", Label: "VS Code 窗口/插件进程", DefaultCapM: 2048},
		},
	},
	{
		ID:   "cap_runtime",
		Name: "开发运行时与脚本兜底",
		Desc: "为易泄漏的脚本或语言服务进程设置安全边界",
		Entries: []presetRuleEntry{
			{Pattern: "node.exe", Label: "Node.js 进程", DefaultCapM: 2048},
			{Pattern: "java.exe", Label: "Java 虚拟机进程", DefaultCapM: 4096},
			{Pattern: "electron.exe", Label: "Electron 应用进程", DefaultCapM: 1024},
		},
	},
}

func (s *Shell) openPresetCenter(mode int) {
	s.refreshRuleMatchCacheAsync()
	s.presetModalMode = mode // 0=白名单, 1=黑名单, 2=内存限额
	s.presetCatIndex = 0
	s.presetSearch = ""
	s.presetOnlyRunning = false
	s.presetSelected = make(map[string]bool)
	s.presetModalOpen = true
}

func (s *Shell) presetCatalogForMode(mode int) []presetCategory {
	switch mode {
	case 1:
		return blacklistPresetCatalog
	case 2:
		return capPresetCatalog
	default:
		return whitelistPresetCatalog
	}
}

func (s *Shell) isPresetEntryInstalled(mode int, pattern string) bool {
	pat := strings.ToLower(strings.TrimSpace(pattern))
	switch mode {
	case 0:
		for _, r := range s.cfg.WhitelistRules {
			if r.Pattern == pat {
				return true
			}
		}
	case 1:
		for _, r := range s.cfg.BlacklistRules {
			if r.Pattern == pat {
				return true
			}
		}
	case 2:
		return s.cfg.ProcessMemoryCapsMB[pat] > 0
	}
	return false
}

func (s *Shell) renderPresetCenterModal(c *ui.Context) {
	t := c.Theme()
	dirty := false
	toastMsg := ""

	ui.Modal(c, &s.presetModalOpen, func() {
		if s.presetSelected == nil {
			s.presetSelected = make(map[string]bool)
		}
		catalog := s.presetCatalogForMode(s.presetModalMode)
		if s.presetCatIndex < 0 || s.presetCatIndex >= len(catalog) {
			s.presetCatIndex = 0
		}

		ui.Column(c).Width(700).Height(510).Padding(16, 18).Gap(12).Children(func() {
			// Header: Title + Mode Switcher (Whitelist / Blacklist / Memory Caps) + Refresh
			ui.Row(c).AlignItems(ui.Center).Gap(10).Children(func() {
				ui.Icon(c, icoSparkles).Size(17, 17).TextColor(t.Accent)
				ui.Text(c, "规则预设中心").FontSize(15).FontWeight(600)
				ui.Spacer(c)

				prevMode := s.presetModalMode
				ui.Segmented(c, &s.presetModalMode, "白名单预设", "黑名单预设", "内存限额预设")
				if s.presetModalMode != prevMode {
					s.presetCatIndex = 0
					s.presetSelected = make(map[string]bool)
					catalog = s.presetCatalogForMode(s.presetModalMode)
				}

				if iconLabelButton(c, icoRefresh, "", false).Padding(5, 8).Tooltip("重新扫描本机正在运行的进程").Clicked() {
					s.refreshRuleMatchCacheAsync()
				}
			})

			// Search & Smart Running-Process Filter Row
			ui.Row(c).AlignItems(ui.Center).Gap(10).Children(func() {
				ui.SearchField(c, &s.presetSearch).Placeholder("搜索软件名称、场景关键词或进程名（如 录屏、网盘、chrome）...").
					Label("搜索预设").Grow(1)

				ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
					ui.Text(c, "仅显示本机正在运行").FontSize(12).TextColor(t.TextMuted).SingleLine()
					ui.Switch(c, &s.presetOnlyRunning).Label("仅显示本机正在运行")
				})
			})

			q := strings.ToLower(strings.TrimSpace(s.presetSearch))

			// Main Master-Detail Split: Left Category List + Right Rule Checklist
			ui.Row(c).Grow(1).MinHeight(0).Gap(12).AlignItems(ui.Stretch).Children(func() {
				// Left Category Rail
				ui.Column(c).Width(205).Shrink(0).FillHeight().Radius(9).Border(1, t.Border).Background(subtleSurfaceBg(t)).Padding(6).Children(func() {
					ui.Scroll(c).Grow(1).FillWidth().Children(func() {
						ui.Column(c).FillWidth().Gap(3).Children(func() {
							for i, cat := range catalog {
								idx := i
								runningHits := 0
								for _, e := range cat.Entries {
									if hits, _ := s.matchRunningCount(e.Pattern); hits > 0 {
										runningHits++
									}
								}
								active := idx == s.presetCatIndex && q == ""
								btn := ui.ButtonBase(c).FillWidth().Padding(8, 10).Radius(7).AlignItems(ui.Center).Gap(6)
								if active {
									btn.Background(cardBg(t)).Border(1, t.Border)
								} else if btn.Hovered() {
									btn.Background(t.SurfaceHover.Alpha(0.6))
								}
								btn.Children(func() {
									ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
										lbl := ui.Text(c, cat.Name).FontSize(12.5).SingleLine()
										if active {
											lbl.FontWeight(600).TextColor(t.Accent)
										}
										sub := fmt.Sprintf("包含 %d 项", len(cat.Entries))
										if runningHits > 0 {
											sub = fmt.Sprintf("本机运行 %d 项", runningHits)
										}
										subCol := t.TextMuted
										if runningHits > 0 {
											subCol = t.Success
										}
										ui.Text(c, sub).FontSize(11).TextColor(subCol).SingleLine()
									})
								})
								if btn.Clicked() {
									s.presetCatIndex = idx
									s.presetSearch = ""
								}
							}
						})
					})
				})

				// Right Entries Panel (shows selected category, or cross-category search hits when typing)
				type displayedPreset struct {
					cat   presetCategory
					entry presetRuleEntry
				}
				var visible []displayedPreset
				headerTitle := ""
				headerDesc := ""

				if q != "" {
					headerTitle = fmt.Sprintf("搜索结果「%s」", s.presetSearch)
					headerDesc = "跨全部场景分组检索匹配的常用规则"
					for _, cat := range catalog {
						catHit := strings.Contains(strings.ToLower(cat.Name), q) || strings.Contains(strings.ToLower(cat.Desc), q)
						for _, e := range cat.Entries {
							if !catHit && !strings.Contains(strings.ToLower(e.Pattern), q) && !strings.Contains(strings.ToLower(e.Label), q) {
								continue
							}
							if s.presetOnlyRunning {
								if hits, _ := s.matchRunningCount(e.Pattern); hits == 0 {
									continue
								}
							}
							visible = append(visible, displayedPreset{cat: cat, entry: e})
						}
					}
				} else if s.presetCatIndex < len(catalog) {
					cat := catalog[s.presetCatIndex]
					headerTitle = cat.Name
					headerDesc = cat.Desc
					for _, e := range cat.Entries {
						if s.presetOnlyRunning {
							if hits, _ := s.matchRunningCount(e.Pattern); hits == 0 {
								continue
							}
						}
						visible = append(visible, displayedPreset{cat: cat, entry: e})
					}
				}

				ui.Column(c).Grow(1).MinWidth(0).FillHeight().Radius(9).Border(1, t.Border).Background(cardBg(t)).Children(func() {
					// Panel Header + Quick Selection Controls
					ui.Row(c).Shrink(0).Padding(10, 14).Background(subtleSurfaceBg(t)).AlignItems(ui.Center).Gap(8).Children(func() {
						ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
							ui.Text(c, headerTitle).FontSize(13).FontWeight(600).SingleLine()
							ui.Text(c, headerDesc).FontSize(11).TextColor(t.TextMuted).SingleLine()
						})
						if iconLabelButton(c, icoCheck, "全选本页", len(visible) == 0).Padding(3, 8).Clicked() {
							for _, item := range visible {
								if !s.isPresetEntryInstalled(s.presetModalMode, item.entry.Pattern) {
									s.presetSelected[item.entry.Pattern] = true
								}
							}
						}
						if iconLabelButton(c, icoSparkles, "选运行中", len(visible) == 0).Padding(3, 8).
							Tooltip("仅勾选本机当前正在运行的软件").Clicked() {
							for _, item := range visible {
								if !s.isPresetEntryInstalled(s.presetModalMode, item.entry.Pattern) {
									if hits, _ := s.matchRunningCount(item.entry.Pattern); hits > 0 {
										s.presetSelected[item.entry.Pattern] = true
									}
								}
							}
						}
					})
					ui.Divider(c)

					if len(visible) == 0 {
						ui.Column(c).Grow(1).FillWidth().Center().Gap(6).Padding(24).Children(func() {
							ui.Text(c, "当前筛选条件下暂无匹配预设").FontSize(13).FontWeight(500).TextColor(t.TextMuted)
							if s.presetOnlyRunning {
								ui.Text(c, "可关闭「仅显示本机正在运行」查看全部内置规则").FontSize(11.5).TextColor(t.TextMuted)
							}
						})
					} else {
						ui.Scroll(c).Grow(1).FillWidth().Children(func() {
							ui.Column(c).FillWidth().Children(func() {
								for idx, item := range visible {
									if idx > 0 {
										ui.Divider(c)
									}
									ent := item.entry
									installed := s.isPresetEntryInstalled(s.presetModalMode, ent.Pattern)
									hits, _ := s.matchRunningCount(ent.Pattern)
									checked := s.presetSelected[ent.Pattern]

									ui.Row(c).Padding(8, 12).AlignItems(ui.Center).Gap(10).Children(func() {
										if installed {
											ui.Box(c).Width(22).Shrink(0).Center().Children(func() {
												ui.Icon(c, icoCheck).Size(14, 14).TextColor(t.Success)
											})
										} else {
											if ui.Checkbox(c, &checked, "").Label(ent.Pattern).Changed() {
												if checked {
													s.presetSelected[ent.Pattern] = true
												} else {
													delete(s.presetSelected, ent.Pattern)
												}
											}
										}

										ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
											ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
												ui.Text(c, ent.Label).FontSize(12.5).FontWeight(500).SingleLine()
												if config.IsWildcardPattern(ent.Pattern) {
													statusPill(c, nil, "通配符", t.Accent)
												}
											})
											ui.Text(c, ent.Pattern).FontSize(11).TextColor(t.TextMuted).SingleLine()
										})

										if s.presetModalMode == 2 && ent.DefaultCapM > 0 {
											statusPill(c, nil, fmt.Sprintf("建议 %d MB", ent.DefaultCapM), t.Warning)
										}
										if hits > 0 {
											statusPill(c, nil, fmt.Sprintf("运行中 (%d)", hits), t.Success)
										}
										if installed {
											statusPill(c, nil, "已添加", t.TextMuted)
										}
									})
								}
							})
						})
					}
				})
			})

			// Footer Bar: Selection count + Batch Actions
			selectedCount := len(s.presetSelected)
			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				if selectedCount > 0 {
					ui.Text(c, fmt.Sprintf("已勾选 %d 条待导入规则", selectedCount)).FontSize(12).FontWeight(500).TextColor(t.Accent)
					if iconLabelButton(c, icoRotateCcw, "取消勾选", false).Padding(4, 9).Clicked() {
						s.presetSelected = make(map[string]bool)
					}
				} else {
					ui.Text(c, "勾选需要保护或限制的软件，也可直接按本机正在运行的程序智能筛选").
						FontSize(11.5).TextColor(t.TextMuted).Grow(1).Shrink(1).SingleLine()
				}

				ui.Spacer(c)

				if iconLabelButton(c, nil, "关闭", false).Padding(5, 12).Clicked() {
					s.presetModalOpen = false
				}

				importLabel := "导入所选规则"
				if selectedCount > 0 {
					importLabel = fmt.Sprintf("导入所选 (%d)", selectedCount)
				}
				if primaryIconButton(c, icoPlus, importLabel, selectedCount == 0).Padding(5, 14).Clicked() && selectedCount > 0 {
					added := 0
					for _, cat := range catalog {
						for _, e := range cat.Entries {
							if !s.presetSelected[e.Pattern] {
								continue
							}
							switch s.presetModalMode {
							case 0:
								if s.cfg.AddWhitelistRule(e.Pattern, e.Label) {
									added++
								}
							case 1:
								if s.cfg.AddBlacklistRule(e.Pattern, e.Label) {
									added++
								}
							case 2:
								if s.cfg.ProcessMemoryCapsMB == nil {
									s.cfg.ProcessMemoryCapsMB = make(map[string]int)
								}
								capM := e.DefaultCapM
								if capM < 64 {
									capM = 1024
								}
								s.cfg.ProcessMemoryCapsMB[strings.ToLower(e.Pattern)] = capM
								added++
							}
						}
					}
					s.presetSelected = make(map[string]bool)
					s.resetRuleEditState()
					dirty = true
					modeName := "白名单"
					if s.presetModalMode == 1 {
						modeName = "黑名单"
					} else if s.presetModalMode == 2 {
						modeName = "内存限额"
					}
					toastMsg = fmt.Sprintf("已成功导入 %d 条规则到%s", added, modeName)
				}
			})
		})
	})

	if dirty {
		s.cfg.Normalize()
		s.exclusionsEdit = s.cfg.ExclusionsCSV()
		if !s.saveConfigOrToast() {
			if s.pendingToast != "" {
				c.Toast(s.pendingToast)
				s.pendingToast = ""
			}
		} else if toastMsg != "" {
			c.Toast(toastMsg)
		}
		s.gov.ApplyPolicy(s.cfg)
		s.refreshRuleMatchCacheAsync()
	}
}
