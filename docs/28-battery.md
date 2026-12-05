# 续航：屏幕、通知灯、不必要的唤醒

> 状态：**原型 ✓（开发机、QEMU）**。息屏、按键唤醒、通知灯慢闪、看过后熄灭、来电闹钟和充电亮屏在自测里通过；模拟器上的通知灯是用户态 LED，内核的定时器触发器按 5 秒的周期让它闪（自测量了周期）。真机上的功耗没有测过：骁龙的一加 6T 有了（[39](39-oneplus-6t.md)），插电亮屏、电源菜单、挂起和电源键唤醒在它上面试过（§1、§3、§7），一夜掉多少电、一次唤醒多少电还没量（§9，R16）。

## 0. 结论

- 屏幕是手机最大的耗电，所以：没有按键就息屏（默认 30 秒，设置里 15 秒到 30 分钟，10 分钟、30 分钟写明更耗电，§4），最后 5 秒先调暗；息屏时渲染器关掉面板，Shell 不再发帧。
- 新短信、新消息、漏接电话**不点亮屏幕**：主板配了通知灯时，它慢闪（5 秒亮 0.2 秒），直到用户在通知中心或对应的应用里看过。
- 软件本身少醒：息屏后 Shell 的例行检查从每秒两次放慢到 5 秒一次；画帧改成有变化才画，空闲的手机不会每秒醒 60 次。
- 哪块板有什么灯、什么背光，写在 SKU 的主板配置里（[24](24-sku-framework.md)），代码经 `hal/` 驱动（[11](11-platform-architecture.md) §「那 hal/ 是什么」）。
- 待机的目标（机主 2026-12-04：直板轻度使用一周，翻盖三天）按手机算了预算，并设计了默认的深度待机（像 Android 的 Doze）：§13，**估计**，**未实现**。

## 1. 屏幕

| 情况 | 屏幕 |
|------|------|
| 超时没有按键 | 先调暗到 20%（有背光设备时），键盘背光同时关掉，再息屏；调暗、熄屏、亮屏和换亮度都是渐变，不跳（[37](37-motion.md) §1，**未上真机**） |
| 键盘背光 | 有的话跟着屏幕亮灭，亮度和屏幕一样（设置 › 显示与亮度）；调暗时先关。主板配置的 `keyboard_backlight` 给它的 LED 名字，不给时用第一个叫 `<设备>::kbd_backlight` 的 LED（内核的命名惯例）；`hal/backlight` 的单元测试和 Shell 的测试 ✓，**未上真机** |
| 自动亮度 | 设置 › 显示与亮度 › 自动亮度（默认关）：背光跟着环境光传感器（`hal/sensor`，IIO），设置的亮度是普通室内（300 勒克斯）时的亮度，暗处降到三成、日光下升到两倍半，在 10% 到 100% 之间。读数按对数平滑，变亮快（约 3 秒）、变暗慢（约 7 秒）；光线在原来的四分之一以内变动不调，免得手挡一下就闪；日光下（1000 勒克斯以上，回到 600 以下才恢复）键盘背光关掉，开不开自动亮度都这样。主板配置的 `light_sensor` 给传感器的 IIO 名字，不给时用第一个测光照的 IIO 设备；没有传感器的机器上是模拟的（设置页写明）。单元测试和自测 ✓，**未上真机** |
| 屏幕上有视频、相机取景、视频通话，或者正在响铃 | 不息屏 |
| 开发者选项「充电时屏幕常亮」开着、接着电源（充电器或电脑） | 不调暗、不息屏，状态栏写「● 充电时屏幕常亮」；电源键、合上翻盖照样熄屏，拔掉电源照常超时（§4.1） |
| 息屏时按任意键 | 点亮；**这一下只点亮**，不做别的（口袋里误按不会打开菜单） |
| 来电、闹钟、插上电源、电脑要求信任 | 自己亮起（6T 上插上电源亮屏，报告 007）；插着电源时状态栏的电池旁有一道闪电，没充满时电池从电量处一格格充满、再从头来，待机界面在日期下面另画一个大电池和百分比，一起动（phone-paint 自己计时，只重画电池那一小块，[37](37-motion.md) §3；**未上真机**） |
| 新短信、新消息、漏接电话 | 有通知灯时不亮，通知灯慢闪；没有通知灯的机型点亮屏幕，之后照常超时。通知照常进通知中心、照常响提示音 |

息屏时：

- Shell 告诉渲染器关掉面板（协议的 `power`，[23](23-renderer-protocol.md)）：phone-paint 关掉显示控制器的扫描输出（CRTC），面板驱动随之给面板和背光断电；亮屏时显示关着期间最后一帧，背光等面板开了再亮（§7）。
- Shell 不画帧也不发帧；例行检查（冻结后台应用、内存、闹钟、任务、USB）5 秒一次，闹钟最多晚 5 秒响。
- 键盘锁照旧由自己的设置决定（设置 › 键盘锁），和息屏是两件事。

插上电源（`hal/power`、`shell/screen.go` 的 `checkCharger`）：

- **算不算插着电**：看充电器（Mains、USB 类的 power_supply）的 `online`；电池自己的 `status` 只在机器上没有一个充电器报 `online` 时才看，也只认 `Charging`。电量计在 100% 拔掉电源以后照样报 `Full`（6T 的 bq27411），以前 `Full` 也算插着电，6T 充满以后拔插充电器屏幕都不亮（[39](39-oneplus-6t.md) §16.11）。快充照旧看 `usb_type`（`[PD]`、`[PD_PPS]`、`[DCP]` 这类，或者 `USB_PD` 类的电源）。
- **插着电，电池却在放电**（`Power.Draining`，2026-12-04 加）：充电器 `online`、电池自己的 `status` 是 `Discharging`：电源给的比手机用的少（电脑的 USB 口最多 500 mA，6T 亮着屏用得更多）。看电池的 `status` 而不看 `current_now`：各家驱动的电流正负号不一样（sysfs 的约定是充进电池为正，老驱动和 `test_power` 反过来），bq27xxx 电量计（6T 的 bq27411）正是在电流为负时报 `Discharging`；而且 `status` 本来就读着，不多一次 I2C 读。省电模式用它（§11）。
- **多快发现**：内核说电源变了（power_supply 的 uevent，插上、拔掉充电器时充电器驱动发）Shell 马上查一次；收不到 uevent 时跟着例行检查（亮屏 0.5 秒、息屏 5 秒一次）。挂起时：6T 的 PMI8998 充电器驱动把插线中断（`usb-plugin`）设成唤醒中断，插上充电器应该叫醒手机，醒来时 uevent 让 Shell 马上亮屏（**未上真机**，[39](39-oneplus-6t.md) §14.10）。
- **提示等充电器认出来**：PMI8998 插上以后要几百毫秒才知道是哪种充电器，这期间 `usb_type` 答 `EAGAIN`（`Power.Detecting`）；屏幕先亮，「正在充电」或「正在快速充电」等认出来再出，最多等 3 秒。

## 2. 通知灯

| 部分 | 做法 |
|------|------|
| 什么时候闪 | 屏幕关着，并且通知中心里有用户还没看过的通知 |
| 什么算看过 | 打开通知中心（全部算看过），或者那个应用到了前台（它的算看过）；应用在前台时它自己的新通知直接算看过 |
| 怎么闪 | `hal/led` 用 LED 类的定时器触发器：`trigger` 写 `timer`，`delay_on` 200、`delay_off` 4800（毫秒），亮度用最大值（短而亮比长而暗省电）。驱动能自己闪的（手机 PMIC 的 LED，比如高通的 LPG）由硬件闪，CPU 不醒；不能的由内核定时器切换，也没有用户态进程参与 |
| 多色灯 | 主板配置的 `notify_color` 给每个通道的强度（F(x)tec Pro1 X 的 `rgb:status`：绿色） |
| 没有灯的板 | 不配 `[leds]`（一加 N100）：息屏时来了没看过的通知就点亮屏幕，之后照常超时息屏 |
| 模拟器 | 内核打开 uleds（`CONFIG_LEDS_USER`），Shell 发现板上该有的灯不存在时自己造一个同名的用户态 LED；定时器触发器照样工作，Shell 读得到内核每次点亮、熄灭它的时刻 |
| 开发机 | 内存里的模拟灯，自测检查它的状态 |

## 3. 软件少醒

| 以前 | 现在 |
|------|------|
| 设备上的 Shell 每 16 毫秒醒一次，看要不要画帧 | 有事件（按键、应用消息、媒体帧、例行检查）后 16 毫秒画一帧，没有就不醒；开机动画期间照旧按帧画 |
| 例行检查固定每 0.5 秒 | 亮屏 0.5 秒，息屏 5 秒 |
| 后台应用 | 已有：离开前台就冻结（cgroup 冻结器），推送和任务按预算统一唤醒（[21](21-push.md)、[22](22-developer-api.md)） |
| 后台应用用了多少 CPU，用户不知道 | Shell 每 30 秒读一次每个应用的 CPU（cgroup 的 `cpu.stat`，没有 cgroup 时读 `/proc/<pid>/stat`），分前台、后台记一天。一个应用不在通话、没在放音乐，却在后台 10 分钟里平均用掉一个核的 5% 以上，就发一条系统通知点名它（一天一次），通知上的「停止」（`s` 键）结束它；设置 › 电池显示电量，并按后台用量列出各应用最近一天的后台、前台 CPU（`settings.get` 的 `energy`） |
| CPU 的频率全由 schedutil 按负载定：闲了一会儿以后的一个键先在小核的低档上跑，等负载涨上去才升频、上大核；后台应用和前台的一样能上大核 | 按下键或手指以后 200 ms 和渲染器报着动画时，Shell 的组（渲染器在里面）和前台应用的组的 `cpu.uclamp.min` 是 40%，这些任务在大核上从约 1.4 GHz 起跑；窗口过了、熄屏时回到 0，闲着不费电（组里没有可运行的任务时下限不算数）。用户打开一个没有进程的应用时，从起进程到它的第一页（冷启动，最多 1.5 s）也这样提，离开它、熄屏马上停；后台起的、还在跑的不提。离开前台的应用 `cpu.uclamp.max` 是小核的容量（6T 上 37.59%），还在跑的后台应用留在小核上；别的进程不动。转储的 `boost` 数窗口和其中的 CPU 时间，`PHONE_BOOST_MIN=0` 关掉（[37](37-motion.md) §5 第 13 条、§2.13，**未上真机**） |
| 息屏后整机还醒着 | 息屏 30 秒后，没有通话、没在放音、没在装更新、没有信任的电脑在用 USB 链路（下面「信任的电脑连着时」；开发者选项另说，§4.1）、也没有应用被推送或任务唤醒着，整机就挂起：板子有挂起到内存（`/sys/power/state` 有 `mem`）就用它，没有就挂起到空闲（`freeze`）。挂起前把 RTC 的唤醒闹钟设在下一个闹钟、定时通知（`notify.schedule`，[22](22-developer-api.md) §4.4）或任务截止前 3 秒，最迟 15 分钟后（维护唤醒：只叫醒 CPU，不叫醒射频，心跳不搭它，§8）；基带的来电、短信和按键随时叫醒它（6T 上基带的 GLINK 通道默认不是唤醒源，`phone-qcom-wake` 的 udev 规则打开它，[39](39-oneplus-6t.md) §16.12；6T 上它确实叫醒手机、取消挂起（机主的现场报告，下面「退避」那段），睡着时来电、短信几秒响**未上真机**）。醒来后先留 10 秒给唤醒带来的事（一条推送、一条短信）。决定挂起前先读内核的 `wakeup_count`，挂起时写回去：其间来了唤醒事件（按了一下键），内核拒绝挂起，事件不会丢（`hal/pm`、`shell/sleep.go`）。别人持着唤醒锁（`/sys/power/wake_lock`，bring-up 镜像的 `phone-bringup`）时内核不挂起、读这个计数也一直等，Shell 就不去睡，醒着的原因写成 `wake lock …`（[39](39-oneplus-6t.md) §16.10）。醒着的原因一变，日志记一行 `sleep: awake (…)`（屏幕亮着、刚熄屏、刚醒、马上有事这几种几秒就过去的不记），一夜没睡的日志说得出为什么；醒来记 `sleep: woke after …s (irq N; wake-up sources …)`，除了 `pm_wakeup_irq`，还写挂起期间 `/sys/class/wakeup` 里 `wakeup_count` 涨了的唤醒源（闹钟、基带、充电器分得开）。bring-up 镜像的 `phone-bringup` 只在电脑配置着 USB 控制台时持着（2026-11-26 以前一直持着，6T 一夜没电，[39](39-oneplus-6t.md) §16.12；6T 上没插电脑时 Shell 照样去挂起，机主的现场报告）。Shell 的时钟改用墙上时间，睡着的时间也算进闹钟和任务的等待里（Go 的单调时钟在挂起时停着）。只在主板配置说能从挂起里叫醒的手机上启用（`sku.json` 的 `suspend`：真机的主板默认能，模拟器的主板不能），开发机上永远不会挂起；能挂起的板子上没有能唤醒系统的按键时（输入设备的 `power/wakeup` 都不是 `enabled`）也不挂起，否则用户叫不醒它 |

**一次挂起失败不再关掉这次开机的睡眠**（2026-11-28，**未上真机**）：以前写 `/sys/power/state` 报了 `EBUSY` 以外的错（一个驱动挂起超时、I/O 出错），Shell 就当这台手机睡不了，这次开机再也不试，熄屏醒一整夜。现在只有说明根本睡不了的错（`EPERM`、`EACCES`、`EROFS`、`ENOENT`、`ENODEV`、`ENOSYS`）才关掉睡眠（日志 `sleep: …; sleep off`）；别的错 30 秒后再试，接连失败一次翻一倍，最长 15 分钟，睡成一次就从 30 秒重新算（日志 `sleep: …; trying again in 30s`，醒着的原因是 `suspend failed`）。错误里带上 `suspend_stats` 记的最后失败的设备、步骤和错误号（`hal/pm`：`(suspend_stats: last failed dev 18800000.wifi, step suspend, errno -110)` 这样）。单元测试 Shell 的 `TestFailedSuspendTriesAgain`、`hal/pm` 的 `TestSuspendFailureNamesTheDevice`，旧代码都失败。

**挂起接连被唤醒事件取消时退避，熄屏时基带安静**（2026-11-28，机主的现场报告：6T 熄屏一个小时每 15 秒试一次挂起，一次都没睡成，看着像死了；[39](39-oneplus-6t.md) §16.17，**未上真机**）：
- 被唤醒事件取消（`pm.ErrAborted`，写回 `wakeup_count` 被拒或内核在挂起途中放弃）的前 3 次照旧醒 10 秒再试；接连 3 次以后隔 30 秒、1 分钟、2 分钟，再往后 2 分钟一次，睡成一次或亮屏就重新算；退避时醒着的原因是 `suspends called off`（电量日志和 `phone-powerlog report` 里和 `suspend failed` 分得开）。日志每个唤醒源在这一串里只记一行（`sleep: suspend aborted by a wake-up event (…)`），第 3 次记一行说要退避，一串结束时记一行总数（`sleep: 7 suspends in a row aborted over 7m50s (…: 5; no source named: 2)`）。写回 `wakeup_count` 被拒时也说是哪个唤醒源（读时记下的事件数涨了的，`hal/pm`）。电源键不受影响：没在挂起里的手机醒着，按键马上亮屏。
- Shell 熄屏、亮屏时告诉 telephonyd（`screen.set`）；屏幕熄着、又没有通话时，telephonyd 让 ModemManager 进 terse（不报信号、注册状态、数据系统状态这些，来电、短信照报），亮屏或来电时退出、同步（[04](04-ui-language-telephonyd.md)）。6T 上基带每条消息都叫醒手机、取消正在进行的挂起，少说话就少取消、少叫醒。插着电也一样安静（安卓插着电时不安静；熄屏时没人看状态栏）。
- 熄屏时触摸不亮屏，不改：手机挂起时触摸屏断电，同一个动作有时亮有时不亮；兜里的触碰会亮屏，触摸芯片还要一直扫。以后做的是双击唤醒（触摸芯片作唤醒源，**未实现**）。
- 6T 上 Wi-Fi 开着时每次挂起多半还会被 Wi-Fi 自己取消（驱动关固件的 QMI 回复走基带的通道，**推断**）：2026-11-29 起 Shell 挂起前给 Wi-Fi 配 WoWLAN，睡着时连着、不再关固件（下一段）。

**睡着时 Wi-Fi 连着**（2026-11-29，[39](39-oneplus-6t.md) §16.17，`shell/wifisleep.go`；单元测试 ✓，旧代码失败；**未上真机**）：没配 WoWLAN 的触发条件时，内核挂起时断开 Wi-Fi、停掉网卡，6T 上停网卡要经 QMI 关 Wi-Fi 固件，回复走基带的通道，这次挂起就被取消了。现在 Shell 每次挂起前（读 `wakeup_count` 以前）经 nl80211 看每块网卡：
- 支持 WoWLAN、不是热点的，触发条件设成 `disconnect`（被踢下线、断开、收不到接入点的信标、接入点换信道时叫醒手机），网卡能自己续组密钥的再加 `GTK rekey failure`；从不设魔术包（网络上谁都能用它叫醒手机）；和现在的不一样才设，别人设的魔术包也去掉。睡着时固件自己维持连接、处理信标，广播、组播不叫醒手机；醒来不用重新扫描、握手、DHCP，推送的连接也不断。驱动这一次进不了 WoW 时内核照旧断开，和以前一样。
- 6T 的 ath10k 只支持 `disconnect`、魔术包、包匹配和 net detect，不能自己续组密钥：接入点换组密钥时手机睡着答不上，接入点把它踢下线，`disconnect` 叫醒它重连。睡着时 Wi-Fi 上来的包不叫醒手机：推送走 Wi-Fi 时，网关的重传赶上手机醒着才收到，最迟 pushd 重连时（下面「熄屏时 Wi-Fi 少干活」；**未实现**的包匹配见 [39](39-oneplus-6t.md) §16.17）。
- 网卡是热点时不设（设着的去掉）：挂起照旧停掉热点。
- 每个 station 接口的节能模式（power save）关着就打开（内核默认开，iwd 不动它）。
- 日志只在状态变了时记一行：`sleep: Wi-Fi phy0 stays connected while the phone sleeps (WoWLAN disconnect; no GTK rekey offload); power save on (wlan0)`，不支持、设不上（带错误）、是热点各一种说法。醒来那一行的中断带上 `/proc/interrupts` 里的名字（`irq 230 WLAN_CE_2` 是 Wi-Fi 叫醒的，`hal/pm`）。
- 同一个镜像上比：`/run/phone/wowlan-off` 在时 Shell 不设（设着的去掉），手机和以前一样，下次开机就没了（[39](39-oneplus-6t.md) §14.28 第 5 步）。

**睡着以后续 DHCP 租约**（2026-11-29，[39](39-oneplus-6t.md) §16.17「没做」第 3 条，`shell/wifilease.go`；单元测试 ✓，旧代码失败；**未上真机**）：Wi-Fi 的地址是 iwd 自己 DHCP 的，续租的时刻 T1 是 ell 的 `CLOCK_MONOTONIC` 定时器，挂起的时间不算，醒来时也不补；路由器按真的时间算租约。睡着时连着以后，T1 要等醒着的时间累计到租期的一半，路由器的租约早到期了，地址可能给了别的设备。iwd 3.12 只有重新连接才重新 DHCP。现在 Shell 每次醒来（外屏的分钟唤醒除外）等 3 秒（叫醒手机的来电先到 Shell），再看一次：
- 租约从内核读：iwd 把租期写成地址的 `valid_lft`，续租时重写；内核按 jiffies 老化它，挂起时也停，`IFA_CACHEINFO` 的 `tstamp` 是上次写的时刻。租期是剩下的加上写了以后醒着的时间，T1 取一半（服务器不给 T1 时 ell 也这么取）；写了以后睡了多久，用 Shell 每次醒来记下的 `CLOCK_BOOTTIME` 比 `CLOCK_MONOTONIC` 多出的那段算。
- 写了以后的时间（睡着的加醒着的）过了 T1、醒着的还没到（iwd 自己还没续）：让 iwd 断开、再连上同一个网络（`Station.Disconnect`、`Network.Connect`），拿新的租约；没连回来就把 Wi-Fi 关了再开（Disconnect 关掉了 iwd 的自动连接，开始了的 Connect 才打开它）。日志一行，比如 `wifi: the DHCP lease on wlan0 (192.168.1.23, 2h0m0s; renewal due after 1h0m0s) was granted 1h11m0s ago, 1h10m0s of it asleep, which iwd's timer does not count; renewed by joining "…" again`，失败时 `… failed (…)`。
- 有通话（经 Wi-Fi 的通话会断）、热点开着时不做，亮着屏时也不做（路由器的租约已经过了还是做），等下次醒来；不做时记一行 `… not renewed now (call)`，同一个租约只记一次。在看、在连时手机不睡。重连几秒，走 Wi-Fi 的推送连接跟着断、跟着重连。

**熄屏时 Wi-Fi 少干活**（2026-11-30，[39](39-oneplus-6t.md) §14.59，`shell/wifiidle.go`；单元测试 ✓，旧代码失败；**未上真机**）：
- 熄屏时 Shell 把每个 station 接口关着的节能模式打开（和挂起前那一步同一个函数），日志 `wifi: screen off: Wi-Fi power save was off on wlan0; turned on`；又见关着时说是不是同一个接口（`… again, 12m0s after the Shell turned it on (the same interface)` 或 `… again: a new interface (index 5, was 3)`）；设不上的错只记一次。亮屏时不关：内核默认就开着，安卓亮屏时也开着。6T 的 ath10k 没有节能的模块参数，经 nl80211 设就够，kario-bsp 不要补丁。
- 熄屏时 Shell 不让 iwd 为它扫描：网络列表（设置的 Wi-Fi 页开着时每 2 秒要一次，以前熄屏后也每 10 秒扫一次）等亮屏；通讯录、日历同步只问连着的网络（以前要整个列表，每次都扫，亮屏时也这样）；网络定位只在换了接入点（或没连着）时扫，连着同一个接入点就当手机没动。iwd 自己连着时不周期扫描，只在信号低于漫游门限时扫（默认配置，没改）。亮屏后 Shell 的扫描照旧。
- 推送（`programs/pushd`，[21](21-push.md) §3.1）：睡着时 WoWLAN 只为断线叫醒手机，网关的心跳和推送被固件丢掉，网关重传约 15 分钟后放弃连接。pushd 的看门狗以前是 Go 的定时器，挂起的时间不算，要醒着的时间累计 3 个心跳才重连（熄屏的手机要好几天）；现在是 `CLOCK_BOOTTIME` 的 timerfd，过了 3 个心跳以后的第一次醒来就重连，Wi-Fi 上大半睡过去的沉默不缩短学到的心跳（移动数据上基带为每个心跳叫醒手机，照旧算 NAT 超时）。心跳间隔不跟接入点的 DTIM 走：DTIM 的延迟（零点几秒）比 pushd 等的 3 个心跳短几个数量级，缩短间隔只多叫醒射频。睡着时走 Wi-Fi 的推送最晚在这次重连时到；马上到要给推送连接配 WoWLAN 的包匹配（**未实现**）。

翻盖改两处（[24](24-sku-framework.md) §9.10.10 的预算要的，`shell/sleep.go`、`shell/outer.go`、`shell/lid.go`；单元测试 ✓，旧代码失败；**未上真机**）：

- **外屏的分钟唤醒**：SKU 的外屏睡着也保持画面（`outer.kind` 是 `memory-lcd` 或 `e-paper`）时，RTC 在每分钟的第 1 秒叫醒手机（RTC 从自己的相位数整秒，最多早响 1 秒，这样也响在新的一分钟里）；这次唤醒把外屏的时间改成新的一分钟，马上再挂起，不留 10 秒，也不跑例行检查。它要是碰上别的事（13 秒内到期的事、通话、醒着的应用、别人的唤醒锁），或者手机在那一分钟前 1 秒以上就醒了（按键、基带），就是一次普通的唤醒，照留 10 秒。维护唤醒照旧在例行检查上次跑过 15 分钟后来，中间的分钟唤醒不推迟它。日志不给每次分钟唤醒记一行：下一次记下的唤醒后面写 `; N short wakes for the outer display's clock before it`。LCD、OLED 的外屏睡着不显示，没有分钟唤醒。
- **合着盖只有一种周期唤醒**：SKU 有盖子、盖子合着时，维护唤醒等推送的下一次心跳（网关发来的那一行反正要叫醒手机，最长 28 分钟，[21](21-push.md) §2），RTC 定在心跳后 10 秒，防它来晚；推送连接靠不上时（断着、还没听到心跳、心跳过了时候）照旧 15 分钟。闹钟、定时通知、任务截止、应用自己连接的心跳照样到时叫醒，什么都不会过期限；多等的只是例行检查里周期性的活（重试、每天的更新检查），从最多 15 分钟变成最多约 28 分钟。
- 盖子的位置由渲染器报（[24](24-sku-framework.md) §9.10.8，2026-11-27，**未上真机**），不报盖子的渲染器下盖子算开着，维护唤醒还是 15 分钟；外屏还没人画（[24](24-sku-framework.md) §9.10.11，**未实现**），分钟唤醒只更新 Shell 记的那份时间。

**信任的电脑连着时**（2026-11-29，`shell/stayawake.go`；单元测试 ✓，旧代码失败；**未上真机**）：以前信任的电脑只要配置着链路（控制器 `configured`），手机就一直不挂起（醒着的原因 `computer on USB`），插着电脑过夜就是一夜不睡。现在默认只在电脑**用着**这条链路时不睡，醒着的原因是 `computer using USB`：
- 共享助手（网络共享、文件传输都经它，[27](27-usb-typec.md) §3.2）1 分钟内读写过：Shell 熄屏后每 5 秒最多读一次它的 `/proc/<pid>/io`（`rchar` 加 `wchar`），读不到就算在用；
- 开发者通道上有请求在跑（`kario device` 的 `syslog -f`、`forward`、`update` 这些挂着的也算），或者 1 分钟内刚结束。

电脑插着却没在用时，熄屏 30 秒后和没插线一样挂起；只开着一个空闲的 SSH 终端也算没在用（dropbear 不归 Shell 管，Shell 看不到它）。文件传输（MTP）不一样：会话开着时助手每 5 秒经 Shell 重列一次电脑看过的文件夹（好把手机上的增删发给电脑，[27](27-usb-typec.md) §3.3），计数一直在动，所以电脑开着这台 MTP 设备时（Windows 插着线就开着）手机不睡，和以前一样；网络共享没有请求时计数不动。要一直连着，打开开发者选项「连着信任的电脑时不休眠」（§4.1）。手机睡着时 USB 链路不通；醒来以后电脑是接着用，还是当拔了线重新枚举（那时手机再问一次信任），**未上真机**。

机主 2026-11-29 报告：没有 bring-up 控制台的 6T 镜像上，信任的电脑连着，熄屏后手机挂起，SSH、文件传输停住。按旧代码那时应该醒着（`computer on USB`），原因这次没查明（**未查明**）：开发者选项用的是同一个条件（信任、`configured`），所以要在 6T 上看日志确认（[39](39-oneplus-6t.md) §14.44）。

**熄屏时谁叫醒 CPU**（2026-11-30，`shell/wakes.go`、`programs/audiod/player.go`、`programs/displayd/main.go`、`programs/smsd/link.go`；单元测试 ✓，旧代码失败；**未上真机**）：熄屏后没挂起的时候（刚熄屏的 30 秒、醒来后的 10 秒、不能挂起的板子、连着电脑），每个定时器到期都把一个 CPU 从空闲里叫出来。开发机上照设备的跑法量（`phone-shell --services spawn --device bar-t9 --gui phone-paint`，渲染器 `PHONE_PAINT_HEADLESS=1`）：30 秒没按键自己熄屏，再等 20 秒，数 10 分钟里每个进程所有线程的自愿上下文切换（`/proc/<pid>/task/*/status` 的 `voluntary_ctxt_switches`：线程每从睡眠里醒来一次加一）。开发机上没有 ModemManager、iwd 这些，telephonyd 接的是模拟的基带；6T 上的量法见 [39](39-oneplus-6t.md) §14.58。

| 进程 | 以前（次/秒） | 现在（次/秒） | 谁叫醒它 | 改了什么 |
|------|------|------|------|------|
| phone-audiod | 292.8 | 0.27 | 放音的循环 20 ms 一拍，没东西放也混一段静音写给声卡（有声卡时 aplay 一直开着它放静音） | 没东西放、没在录、没有通话满 3 秒（150 拍）就待机：关掉声卡（aplay 退出），不再取拍，直到来一个请求（放音、录音，任何 RPC），像安卓 AudioFlinger 的 3 秒待机。待机后的第一声要等 aplay 起来 |
| phone-shell | 9.95 | 2.59 | 主循环的看门狗每秒一拍（每拍让主循环转一圈，牵动好几个线程），例行检查、渲染器的看门狗各 5 秒、各在自己的时刻；每个事件以后还设一个帧定时器（熄屏时并不画）；开机动画时熄屏，帧定时器 0 延迟地空转到动画结束 | 熄屏后三个定时器对齐到同一个格子（从 `loopEpoch` 起 5 秒的整数倍）一起醒：看门狗 5 秒一拍、15 秒没转算卡住（还远在 systemd 的 60 秒以内），渲染器 15 秒问一次；熄屏时不设帧定时器（开机动画的也不设，亮屏时接着画）。剩下的是每次例行检查的活分到 Go 的十几个线程上（一次检查约 13 次切换） |
| phone-paint | 0.40 | 0.13 | Shell 每 5 秒问一次「还活着吗」 | 熄屏时 15 秒问一次 |
| phone-displayd | 0.62 | 0.39 | 没配温度区（`--thermal-zones`，现在没有一个 SKU 配）也每 10 秒读一次 | 没有温度区就不起这个定时器 |
| phone-smsd | 0.63 | 0.55 | 存不下的消息的重试定时器每 30 秒醒一次，什么都没存不下也醒 | 有存不下的才设定时器；还剩每分钟查一次发送中的消息（`sweep`） |
| phone-pushgw（两个） | 1.64、1.58 | 1.63、1.25 | 开发机上模拟的推送网关自己（心跳、集群） | 不改：手机上没有它（每日镜像在手机上起的网关除外） |
| phone-pushd | 1.11 | 0.97 | 推送连接的心跳、网关的消息 | 不改：心跳要有 |
| phone-nfcd | 0.61 | 0.35 | 每分钟一次闲置检查和 Go 运行时 | 没改（两次的差别在 Go 运行时） |
| phone-mediad、phone-keystored、phone-imed | 0.40、0.39、0.24 | 0.40、0.41、0.23 | Go 运行时自己：每 2 分钟一次强制 GC、还内存给系统 | 不改 |
| 合计（还有 storesrv、chatsrv 各 0.03） | 310.5 | 9.2 | | |

Shell 自己也数：转储的 `screen_off_wakes` 是熄屏以来它的定时器到期的不同时刻（`timer_instants`）、主循环跑的事件（`loop_events`）、例行检查的次数（`housekeeping_turns`）和响了的帧定时器（`frame_timers`），亮屏时停。上面那次熄屏 641 秒：129 个时刻（每 5 秒一个）、129 次检查、317 个事件、0 个帧定时器。数的是到期的时刻，不是定时器真跑的时候：机器忙时定时器晚到，不会多数。这些只在开发机上量过；QEMU 和 6T 上**未验证**（[39](39-oneplus-6t.md) §14.58）。

## 4. 设置

设置 › 键盘锁：上面是「自动锁定」，下面是「息屏」（15 秒、30 秒、1 分钟、2 分钟、5 分钟、10 分钟、30 分钟，默认 30 秒；最后两个和安卓的最长两档一样，2026-11-29 加的，那两行写着「更耗电：屏幕最费电」，选了它们设置 › 电池也提醒一句）。每种机型都一样。设置项 `screen_off`（秒，`screen_off_choices` 里的一个，0 是默认值；2026-11-29 以前 0 其实设不进去）。

### 4.1 开发者选项（2026-11-29，`shell/stayawake.go`、`apps/settings/devoptions.go`；单元测试 ✓，旧代码失败；**未上真机**）

开发者模式（[27](27-usb-typec.md) §4）开着时，设置 › 更多设置里「开发者模式」下面多一行「开发者选项」，里面两个开关，默认都关。没开开发者模式时设不上（`settings.set` 回 `developer options need developer mode`）；关掉开发者模式时两个一起关掉（像安卓），日志 `developer option … off (developer mode off)`。

| 开关 | 做什么 | 状态栏 | 日志 |
|------|--------|--------|------|
| 充电时屏幕常亮（`stay_awake`） | 接着电源（充电器或电脑：`Power.Charging`）时屏幕不调暗、不超时，像安卓的「保持唤醒状态」；电源键、合上翻盖照样熄屏，按键再点亮；拔掉电源照常超时。插着电，所以不因电量低放手 | 「● 充电时屏幕常亮」 | `screen: kept on while charging (developer option)`；`screen: no longer kept on (external power out)`（或 `option off`、`developer mode off`） |
| 连着信任的电脑时不休眠（`usb_awake`） | 用户信任过的电脑配置着 USB 链路（控制器 `configured`）时 Shell 不挂起，屏幕照样熄灭：SSH、文件传输熄屏后不断。拔线、信任结束、关掉开发者模式、电量低于 15% 时放手，回到 20% 又保持（[27](27-usb-typec.md) §4.3） | 「● 为电脑保持唤醒」 | `sleep: kept awake for the trusted computer (developer option)`；`sleep: no longer kept awake for the computer (the computer is gone)`（或 `battery at 14%, below 15%`、`option off`、`developer mode off`）；醒着的原因是 `trusted computer (developer option)` |

- 两个都保持着时状态栏写「● 保持唤醒：充电、电脑」（`mid_kind` 是 `awake`，让给通话、录音、电脑按键、后台定位、安全画面，[23](23-renderer-protocol.md)）。设置 › 电池在有一个保持着时写「现在有开发者选项让手机保持唤醒，更耗电」；开发者选项那一页写着现在是不是保持着，电量低放手了也写出来（`settings.get` 的 `developer`，[22](22-developer-api.md) §4.5）。
- **怎么不睡**：只是 Shell 的睡眠决定（`sleepPlan`）多一个醒着的原因，不持唤醒锁，也不让 CPU 空转；其余照旧（别的醒着的原因、闹钟和 RTC 的唤醒、`sleep: awake (…)` 的日志）。拔线后充电器的 uevent 一来 Shell 就重读控制器、忘掉信任；没有充电器能说的板子等下一次例行检查（熄屏时 5 秒一次）；接着的那次睡眠决定就挂起，所以几秒内照常睡。
- **不看机型**：九宫格、全键盘、横屏全键盘、触屏、翻盖都一样（单元测试逐个跑过）；翻盖合着时屏幕灭着，「连着信任的电脑时不休眠」照样不让睡。

## 5. 测试

| 用例 | 测什么 |
|------|--------|
| 没有通知灯的机型 | 去掉通知灯，息屏时来短信，屏幕亮起；再过超时又息屏 |
| 挂起 | 设一个 2 分钟后的闹钟，打开挂起，息屏 30 秒后整机挂起，RTC 叫醒它，闹钟照常响（定时通知的唤醒时间由 Shell 的单元测试 `TestScheduledFiresWhileFrozen` 查，挂起的自测里没有它）。开发机和模拟器上都是模拟的挂起（把 Shell 的时钟拨到唤醒时间）：模拟器真挂起到空闲后叫不醒（它的 RTC，pl031，没给挂起到空闲设唤醒中断；虚拟键盘也不是唤醒源），所以那里默认不挂起；真的挂起和唤醒：6T 上手动挂起、电源键叫醒 ✓（[39](39-oneplus-6t.md) §16.9），Shell 的挂起被基带取消过（§3 表后），RTC 叫醒、闹钟照常响**未上真机** |
| 后台耗电 | 计算器在后台被记上 40 秒 CPU（`cpu-charge`），系统通知点名它，在通知里按「停止」结束它 |
| 设置 › 电池 | 上一条之后打开电池页，计算器列在里面，后台 40 秒 |
| 应用自己的长连接（[21](21-push.md) §8） | 设置 › 电池的「自己的连接」里有它：系统为它醒 1 次、约 0.9 mAh；`push` 包的单元测试 `TestBatchedHeartbeats`、`TestPowerTable` 核对 §8 的表 |
| 屏幕省电 | 打开超时，时间快进 31 秒后息屏；息屏时来短信，屏幕不亮，灯慢闪；按一下键只点亮（还在待机界面）；再息屏灯又闪；打开通知中心看过后再息屏，灯不闪 |
| 通知灯（模拟器） | 用户态 LED：内核的定时器触发器按 5 秒的周期（上下差五分之一以内）点亮了至少 2 次 |
| 充电 | 息屏时插上 PD 充电器，屏幕亮起，提示「正在快速充电」；像素渲染器的截图 `78-charging`：待机界面上充电的电池（快照里停在电量处）、状态栏的闪电 |
| 息屏时间 | 设置 › 键盘锁 › 息屏 选 30 分钟，那一行写着「更耗电：屏幕最费电」，电池页提醒「要 30 分钟 不按键屏幕才熄灭」；29 分钟时屏还亮，30 分钟时熄屏。开发机 ✓（2026-11-29） |
| 开发者选项「充电时屏幕常亮」 | 开发者模式下经命令面板打开开发者选项、打开它；插着电时状态栏「● 充电时屏幕常亮」，一个小时不熄屏；电源键照样熄屏；拔掉电源照常超时；关掉开发者模式时它跟着关。开发机 ✓（2026-11-29） |
| 开发者选项「连着信任的电脑时不休眠」 | 打开后插线、信任，状态栏「● 为电脑保持唤醒」，熄屏后醒着的原因是 `trusted computer (developer option)`；拔线后 15 秒内挂起；关掉它再信任，电脑没在用，照样挂起（开发机上模拟的线和模拟的挂起 ✓，2026-11-29；模拟器上 dummy_hcd **还没跑过**） |
| 省电模式（§11） | 设置 › 电池里打开、关掉，那一行说它在做什么，接着电源时写「暂停」；接着带不动的电源（`power 40 charging weak`）先暂停，快进 61 秒后又写「已开启：减少动画」（2026-12-04 加，旧代码上失败）；开着时状态栏有 🍃，接着电源时也有（2026-12-01 加），关掉后没有；打开时 15 秒不按键熄屏，关掉后 16 秒还亮；电量到 15% 自己打开、提示；在 15% 以下关掉后到 10% 不再自己打开，充过电再降就打开。2026-11-30 开发机 ✓（`KARIO_E2E_PART=power` 的 `TestSelftestScenario`，两遍；`make selftest` 没排到测试锁，**未跑**） |
| 系统更新：省电模式开着时自动更新不检查、不下载（§11，在 `#part update`） | 模拟的 A/B 手机，服务器有 9.0.0：打开省电模式和自动更新，Shell 说 `not now: battery saver`；快进一小时还是这样；关掉省电模式，下一次例行检查就在后台装好 9.0.0 |
| Shell 的 `TestBatterySaver*`、设置的 `TestBatterySaverRows`、phone-paint 的 `the_battery_saver_colours_the_battery`（§11） | 见 §11「测试」 |
| Shell 的 `TestScreenOffLongChoices`、`TestStayAwakeWhileCharging`、`TestUSBAwakeOption`、`TestTrustedComputerAwakeOnlyWhileInUse`，设置的 `TestLongScreenOffCostsBattery`、`TestDevOptionsRowAndPage`、`TestDevOptionsToggle`（§3「信任的电脑连着时」、§4、§4.1） | 600、1800 秒设得进，900、600.5、−1 不行，0 是默认；1800 秒时 29 分钟还亮、30 分钟熄屏；「充电时屏幕常亮」在九宫格、全键盘、横屏全键盘、触屏、翻盖上一样：插着电一小时不熄屏、电源键和合盖照样熄屏、拔电照常超时、状态栏和日志；「连着信任的电脑时不休眠」：没开发者模式设不上，熄屏不挂起，14%、19% 放手、20% 又保持，拔线、信任结束、关掉开发者模式就挂起，日志和状态栏；两个都关时空闲的电脑不挡挂起，助手的 I/O 计数动了、读不到、开发者请求在跑或刚结束时挡 1 分钟；设置里开发者选项那一行只在开发者模式下有，开关、「现在」的说明、10 和 30 分钟那两行和电池页的提醒。旧代码上都失败（没有这些设置；空闲的电脑也一直挡着挂起） |
| `hal/power` 单元测试，Shell 的 `TestPluggingInAtAFullBatteryLightsTheScreen`、`TestTheHousekeepingGoesOnWhileTheChargerIsDetected`、`TestAChargerUeventChecksTheChargerAtOnce`（假的 sysfs 目录） | 6T 那样电池 `Full`、充电器离线算没插电，插回去屏幕亮、出提示；充电器在线时不管电池说什么都算插着；USB 充电、笔记本的 Mains、没有充电器只有电池（只认 `Charging`）；`usb_type` 答 `EAGAIN` 时马上返回、算正在认（一个空的 FIFO 代替它），例行检查照走，提示等认出来；充电器的 uevent 让 Shell 马上查 |
| `hal` 单元测试 | 读写设备属性（`ReadAttr`、`WriteAttr`）：答 `EAGAIN` 的读和写马上报错（`os.ReadFile` 在同样的文件上一直等，§7） |
| `hal/powerlog`、`programs/powerlogcmd`（`phone-powerlog`）单元测试，Shell 的 `TestPowerLogLines`、`TestDevBugreport`（§5.1） | 假的 6T 那样的 sysfs、procfs、debugfs 上：一行只有变了的数、列表变了才写、文件和 Shell 开头写全的一行、2 MB 换文件；一夜的样例做成表，表里每个数手算过（挂起、醒着熄屏、亮屏各多少时间和 mA、谁叫醒的、唤醒源、网卡、CPU、空闲状态、SoC 的睡眠）；跨两次开机；按频率的时间（`freq_test.go`）：假的 cpufreq 和 GPU 的 devfreq（UFS 的 devfreq 不读），全的一行写表、之后只写涨了多少，热插拔后从头再来的、回绕的计数不是负数，策略读不到时不写、回来时写表，都读不到时写 `nofreq`；亮屏、醒着熄屏、插着电源的四档占比和平均频率每个数手算过（Shell 重启后计数从 0 来、一行坏了的计数不算），读不到的是 unknown 不是 0；旧日志的表和旧代码的输出一字不差，旧的读法读新日志表不变；命令的参数和时间写法、`stage.sh` 和 `kario-system` 里有它；Shell 在开机、熄屏、挂起、醒来、醒着 5 分钟、亮屏时各记一行，原因对；错误报告里有日志和表 |
| `hal/powerlog` 的 `TestStandbyNight`、`TestStandbyRestartAndCharger`、`TestStandbyNowAndRawFiles`，Shell 的 `TestDevStandbyReport`、`TestPowerLogShellCounters`，`devctl`、`phone-dev`、`phone-powerlog`、`kario device` 的待机报告参数（§5.2） | 见 §5.2「测试」：每小时的表每个数手算过、Shell 重启后计数从 0 算（读法不改时失败）、没有 `charge_now` 时用 `current_now`、开机以来那一节和原始文件、bring-up 镜像上 root 的门和存下的压缩包、Shell 的计数进电量日志 |
| Shell 的 `TestFailedSuspendTriesAgain`、`hal/pm` 的 `TestSuspendFailureNamesTheDevice`（§3 表后） | 挂起超时 30 秒后再试、再失败 1 分钟后，睡成以后重新算；`EPERM` 关掉睡眠；错误里有 `suspend_stats` 的设备、步骤、错误号。旧代码都失败 |
| Shell 的 `TestAbortedSuspendsBackOff`、`hal/pm` 的 `TestWokenByNamesTheWakeUpSources`（§3 表后） | 接连被取消的挂起 10 秒、10 秒后再试，以后 30 秒、1 分钟、2 分钟、2 分钟；每个唤醒源一串里一行，一串结束一行总数，亮屏以后马上再试；写回 `wakeup_count` 被拒时说出事件数涨了的唤醒源。旧代码都失败 |
| telephonyd 的 `test_quiet`、`mm_test.py` 的 `quiet_*`（`make telephonyd`、`make mm-selftest`，§3 表后） | 熄屏、没有通话时基带安静，来电、挂断、亮屏跟着变，没听到 `screen.set` 不动基带；对模拟的 ModemManager 发 `SIGUSR1`、`SIGUSR2`，它重启以后再发，不接这两个信号的不发 |
| `hal/led`、`hal/backlight`、`hal/pm` 单元测试 | 定时器触发器的写法、多色灯的强度、关灯；背光的百分比和开关、渐变（沿 CIE 明度、中途换目标不跳、渐暗到最暗再关、渐暗途中亮回来，假的 sysfs 目录），LED 类的背光（键盘的 `::kbd_backlight`、厂商内核的 `lcd-backlight`：关是亮度 0，再开回到原来的亮度）；挂起的握手（`wakeup_count` 写回）、唤醒闹钟设上又清掉（`+N`，板子说 `absolute` 时写唤醒时刻，向上取整到秒）、有 `mem` 用 `mem`，没有 RTC 唤醒闹钟就不挂起 |
| `hal/rtc`、`programs/clockcmd`（`phone-clock`）、Shell 的时钟单元测试（§6） | 读 RTC（假的 sysfs）、在它跳秒时量偏移、存取偏移文件；开机按 RTC 加偏移设时钟，RTC 从头数了、时钟已经对了就不设；时钟不归自己（chroot、`PHONE_CLOCK=host`、不是 root）时不设、不存、不写；关机只在 NTP 同步着、偏移变了时存；只读的 RTC 上手动设的时间和 NITZ 存成偏移、不写 RTC，NTP 同步着时跟上漂移，量偏移时又设了时间就再量一次；能设的 RTC 写进去（经 timedated 设的不重写；NITZ 不经 timedated）；自测的 `timeshift` 不碰系统时钟和 RTC；phone-fw 装上并启用 `phone-clock.service`，排在 `sysinit.target`、`time-set.target`、systemd-timesyncd 之前 |
| Shell 的 `TestBoostOnInputAndMotion`、`TestBoostDropsWithTheScreenOff`、`TestBoostFollowsTheFront`、`TestBoostLiftsParentsOnly`、`TestBoostCountsCPU`、`TestBoostOffWithoutUclamp`、`TestLittleShare`、`TestBoostColdStartUntilTheFirstPage`、`TestBoostColdStartCapped`、`TestBoostColdStartEnds`、`TestBoostColdStartNotForACrashLoop`、`TestBoostColdOpen`、`TestBoostColdOpenEndsWithTheApp`（假的 cgroupfs、6T 那样的 `cpu_capacity`；§3 表里提频那一行） | 键、触摸和动画时 Shell 和前台应用的组下限 40，过后、熄屏时 0，连着的键接着窗口；冷启动提到第一页（再一个窗口）、最多 1.5 s，离开、熄屏、进程没了马上停，还在跑的、后台起的、崩溃循环的不提；父组抬起来、比 40 高的不降、重建的再抬；离开前台的上限 37.59（内核取整回来正好是小核的容量），前台的 `max`；窗口里、外的 CPU 时间分开数；内核没有组的 uclamp 时什么都不写、日志说为什么，窗口照数 |
| Shell 的 `TestScreenOffWakeBudget`（§3「熄屏时谁叫醒 CPU」） | 设备的主循环（`RunFrames`）带着主循环和渲染器的看门狗，熄屏后例行检查转 30 圈（格子缩成 100 ms）：Shell 的定时器到期的不同时刻不比这段时间的格数多（熄屏前设下的最多多 3 个），一圈的事件不到 3 个，帧定时器最多 1 个。数时刻和事件，不数时间，机器忙时不会误报。旧代码失败（35 格里 66 个时刻；开机动画时帧定时器空转了一百多万次） |
| audiod 的 `TestPlayerStandsBy`，displayd 的 `TestThermalWatch`，smsd 的 `TestNothingHeldNoRetry`（§3「熄屏时谁叫醒 CPU」） | 150 拍没东西放就关声卡、不再取拍，放铃声的请求叫醒它，铃声放着时不关；没有温度区时一拍也不取，有就每拍读；没有存不下的消息时重试定时器一次也不响（存不下时照旧重试由原来的 `TestHeldMessageComesOnceSpaceIsFreed` 查）。旧代码都失败 |
| `tools/phone_chroot_test.py` 的 `test_wakeups_names_what_wakes_the_phone` | 手机上的 `wakeups` 步骤（[39](39-oneplus-6t.md) §14.58）在假的 `/proc` 上：每个进程、每个中断醒了几次，从多到少，没动的不列；挂起次数、`timer_list` 里的定时器；没有 Shell 回答时说出来 |

| 关机充电的单元测试（`programs/chargercmd`、Shell 的 `TestStandbyFollowsTheSettings`）和 `yocto/charger-generator-test.py`（§10） | 亮 5 秒熄屏，短按电源键亮、灭，按住重启进系统（之后什么都不理；重启失败下一次按住再试），拔掉充电器 3 秒后关机、屏幕亮着说明，3 秒内插回去接着充，起来时没有充电器就关机，没有电池永远不关机，提示跟着电量（充满、快充），熄屏时不画；整个程序接一个假的渲染器和假的 sysfs（握手、`keys`、帧、按住以后的「正在开机…」、状态文件）；语言、时区、12/24 小时制、主题和亮度照 Shell 的设置；生成器在 6T 正常开机、充电开机的命令行上（报告 007 的原样）、模拟器的命令行、6T 充电开机时 `androidboot.mode=charger` 后面又跟着 `androidboot.mode=normal`（报告 008）、`charger` 在 `normal` 前后都算、两个 `normal`、`systemd.unit=` 留给 systemd、空命令行；单元文件的依赖和顺序，黑名单里的模块在 6T 的内核里是模块 |
| QEMU 上的关机充电（`make yocto-charger-test`，`yocto/qemu-charger.sh`，§10） | 带 `androidboot.mode=charger` 开机：生成器选了 `phone-charger.target`；`test_power` 的电池 50%、充着电，充电画面亮着；Shell、telephonyd、ModemManager、iwd、蓝牙、multi-user.target 都没起；30 秒内自己熄屏，按电源键亮；拔掉模拟的充电器以后模拟器自己关机。2026-11-26 ✓：开机约 18 秒出充电画面，5 秒后熄屏，电源键亮屏（面板 2 ms），拔掉充电器 3.05 秒后 `poweroff`，再 3.3 秒 `reboot: Power down`，整个运行 35 秒；检查第一次没过是检查自己错了（测试服务也是目标的一员，目标在它结束前还在等启动，不是 active），改成认排着的启动任务 |

自测开头把超时关掉（脚本的按键会被用来点亮屏幕），只在上面这些用例里打开（`screen-auto on`）。

### 5.1 电量日志（2026-11-28，**未上真机**）

一夜掉了多少电、为什么掉，以前只能早上比一比前后的快照（[39](39-oneplus-6t.md) §14.19）。现在能挂起的手机上（§3 表最后一行说的那些；开发机、模拟器上没有），Shell 自己记一份电量日志：状态目录里的 `power.jsonl`（设备上 `/var/lib/phone/power.jsonl`，在闪存上，电池耗尽了也留得下；`/run` 在内存里，留不下）。测试镜像和日常镜像都有，不用打开。

- **什么时候记一行**：Shell 起来时；亮屏、熄屏时（带原因）；每次挂起前（`suspend`，写完才挂起，带 RTC 定在几点）；醒来（`resume`，带 `pm_wakeup_irq` 和这次挂起期间报了事件的唤醒源；内核放弃是 `aborted`，失败是 `failed`，带错误）；醒着时每 5 分钟（`tick`，带 Shell 说的醒着的原因，§3）。挂起时 Go 的定时器停着，日志自己不叫醒手机。
- **记什么**（读 sysfs、procfs、debugfs，读不到的不记）：电池的电量、电压、电流、剩余电量、满电量、温度、插没插电源；`/sys/power/suspend_stats`；每个唤醒源的事件数、叫醒次数、持有次数和时间（`/sys/class/wakeup`，不要 debugfs）和正持着的；`/proc/interrupts` 每个中断的次数；每个 CPU 空闲状态的驻留时间和次数（cpuidle，也有挂起到空闲时的 `s2idle/`）；`/proc/stat` 的忙和闲；电源域的空闲状态（debugfs 的 `pm_genpd`）；SoC 的睡眠计数（debugfs 的 `qcom_stats`：aosd、cxsd、ddr 和各子系统；要内核的 `CONFIG_QCOM_STATS`，`phone-qcom.cfg` 2026-11-28 加了）；每个服务和每个应用的 CPU 时间（cgroup 的 `cpu.stat`：`system.slice` 和 `phone-apps.slice`）；CPU 每个调频策略和 GPU 在每个频率上的时间（下面「按频率的时间」）；网卡收发的字节和连没连着；挂起前还记开着的稳压器和运行时没睡的设备（platform、i2c、spi 设备里 `runtime_status` 是 `active` 的）。
- **多大**：一行一个 JSON，只写和上一行比变了的数；文件开头和 Shell 起来时写全的一行；列表（持着的唤醒源、开着的稳压器……）变了才写。到 2 MB 改名成 `power.jsonl.1` 再开一个新的，最多约 4 MB。读文件、写行都在 Shell 的主循环之外，排队的满了就丢一行、记下丢了几行；挂起前那一行等它写完才挂起，最多等 2 秒（`powerlog.SyncWait`：磁盘卡住、一个属性读不出来时也不能挡着手机睡，`TestSyncDoesNotHoldUpTheSuspend`，旧代码一直等，失败）。
- **按频率的时间**（2026-11-30，**未上真机**）：醒着时 CPU 和 GPU 干了多少活，一夜待机掉电（报告 009 第 026 项）和按键提频怎么调（§3 表、[39](39-oneplus-6t.md) §14.47）都要它。读的是每个调频策略的 `/sys/devices/system/cpu/cpufreq/policy*/stats/time_in_state`（每个频率 kHz 和时间，内核按 USER_HZ 记，10 ms 一格；名字 `policy0`、`policy4`）和 GPU 的 devfreq `/sys/class/devfreq/*gpu*/trans_stat`（表的最后一列是每个频率的毫秒数；名字 `gpu`；GPU 睡着（运行时挂起）时 devfreq 不计时，所以它的时间是 GPU 开着的时间）；别的 devfreq（UFS 的）不读。记在每行的 `freq` 里，是旧的读法不认识、跳过的一个字段（`TestOldReaderIgnoresFreq`；另外用 e3beba3 的 `Report` 读过新格式的日志，除了这一节一字不差），新的读法遇到没有它的行（旧日志）照样读，表和以前一字不差（`TestReportOldLog`，`testdata/old-night.txt` 是旧代码的输出）。为了行小：全的一行和某个钟上一行没读到、频率表变了时，写频率和累计的时间（`{"khz":[…],"ms":[…]}`）；别的行只写每个频率比上一行多了多少，末尾的 0 不写，一个也没多是 `{}`。6T 上全的一行约多 1 KB，别的行几十到三百字节（**推断**：两个策略 18 和 25 个频率，GPU 7 个）。计数器会从头再来（CPU 热插拔时内核重建统计、有人写了 `stats/reset`）或回绕（旧内核 `trans_stat` 的毫秒是 32 位）：一个计数比上一行小就从 0 算起，总和比上一行小就整张表从 0 算起，永远不会是负的；读的时候一段里一个钟数的时间超过这一段醒着的时间再加它的四分之一和 2 秒，就当这一段这个钟没读到，不会是个巨大的数。一个钟这一行读不到（一个策略的 CPU 都下线时读它是 `EBUSY`）就不写，那两段算「没读到」。一个 CPU 策略也读不到（没有 cpufreq（QEMU），或内核没有 `CONFIG_CPU_FREQ_STAT`）、找不到 GPU 的 devfreq 时，列表 `nofreq` 写 `cpu`、`gpu`，表里说 **unknown**，不说 0。6T 的内核：`phone-qcom.cfg` 有 `CONFIG_CPU_FREQ_STAT=y`（随按键提频加的），fajita-work 2026-11-30 最后一次构建的 `.config`（Linux 7.1-rc1）里有它，也有 `CONFIG_PM_DEVFREQ=y`、`CONFIG_ARM_QCOM_CPUFREQ_HW=y`，不用改 kario-bsp。
- **开销**（**推断**）：一行读几十到几百个小文件，几毫秒；醒着时每 5 分钟一行，加上每次挂起、醒来各一行。
- **读**：`phone-powerlog report [-since 时间] [-until 时间] [-state-dir 目录] [文件…]`（`kario-system` 里的一个程序，代码在 `hal/powerlog`、`programs/powerlogcmd`）把日志变成表：
  - 挂起、醒着熄屏、亮屏、插着电源各多少时间，掉了多少 mAh、平均多少 mA、每小时掉满电量的百分之几；照挂起时的速度、照这份日志里熄屏时的速度，8 小时各掉百分之几；
  - 挂起几次、几次被唤醒事件取消、几次失败，挂起时间的中位数和最长；醒来以后熄屏醒着多久；
  - 谁叫醒的（醒来那一行的唤醒源，没有就是中断）；唤醒源表（基带、Wi-Fi、ADSP、RTC、按键、充电器各算一类）、基带和 Wi-Fi 一共叫醒几次；网卡挂起一次断了几次；Shell 说的醒着的原因各多少时间；
  - 按频率的时间（`Time at each frequency while awake`，日志里有 `freq` 或 `nofreq` 时才有这一节）：每个钟（`policy0`、`policy4`、`gpu`）一块，亮屏、醒着熄屏（挂起那几段醒着的部分也算这里，和 `Time` 表一样）、插着电源各一行：`counted` 是计数器涨了多少（CPU 约等于醒着的时间；GPU 是它开着的时间），`of awake` 是它占读到的那些段醒着的时间的百分之几，`not read` 是这一状态里这个钟没读到的醒着的时间，接着四档：这个钟在日志里最低到最高的频率平分成四段，表头写每档里的频率（MHz），格里是每档占 `counted` 的百分之几，最后 `avg` 是按时间加权的平均频率（总周期数除以时间）。一个状态里这个钟一段也没读到，写 `unknown`；哪个 CPU 策略都没有、没有 GPU 的 devfreq 时最后写 `CPU: unknown (…)`、`GPU: unknown (…)`；
  - 中断（全部和挂起期间的）、服务和应用的 CPU 时间、CPU 空闲状态；SoC 的睡眠模式（aosd、cxsd、ddr 各占挂起时间的百分之几）、电源域；最后一次挂起前开着的稳压器和没睡的设备；挂起失败的原因。
  时间写 `@unix 秒`、RFC 3339 或 `HH:MM`（今天的，还没到就是昨天的）；不给文件就读状态目录的两个。手机上 `$W power-report[=HH:MM]` 和 `$W power-stop` 跑它（[39](39-oneplus-6t.md) §14.19）；开发者模式的错误报告带上日志和这张表（`power/`）。
- 测试见 §5 表；**未上真机**：6T 上读得到哪些（debugfs 有没有挂上、`qcom_stats` 在不在、电量计给不给电流）要第一次跑时看（[39](39-oneplus-6t.md) §14.19）；按频率的时间读不读得到、对不对见 [39](39-oneplus-6t.md) §14.57。
- 一夜只看待机的，用 §5.2 的待机报告：按小时分，带内核的计数和原始文件。

### 5.2 待机报告：`phone-dev standby-report`（2026-12-05，单元测试 ✓、开发机自测 ✓；**未上真机**）

机主说 6T 待机一天掉 20 % 左右，没人知道电去了哪。测试的人一夜只要一个命令：早上在 USB 控制台（或 `ssh root@172.16.42.1`）里跑 `phone-dev standby-report [-hours N]`（最近 N 小时，默认 12，最多 168），文字打在屏幕上，同一份连原始文件存在手机上。一夜的步骤见 [39](39-oneplus-6t.md) §14.19 第 2 项。

- **谁能跑**：经 Shell 的开发者通道（`devctl` 的 `standby-report`，`shell/devstandby.go`），门和问题报告一样（`devConsoleGate`，[27](27-usb-typec.md) §4）：开发者模式加信任的数据线，或者 bring-up 镜像（有 `/usr/libexec/phone-bringup`）上的 root，不要开发者模式。日常镜像上电脑跑 `kario device standby-report [-hours N]`。只读计数，不改什么。
- **打出什么**（`hal/powerlog` 的 `Standby`；电量日志 §5.1 的这一段时间，加上读的那一刻内核的计数）：
  - 开头：记了多久、其中多久用电池、亮屏多久；挂起多久、占记下的时间的百分之几、醒来几次、几次挂起被唤醒事件取消、几次失败，`suspend_stats` 这段时间涨了多少；挂起时每个 CPU 空闲状态占 CPU 时间的百分之几（cpuidle 的 `s2idle/time`：s2idle 的驻留）；`qcom_stats` 的 aosd、cxsd、ddr 占挂起时间、各子系统睡着占全部时间的百分之几；每小时醒来几次，按叫醒它的是什么分（RTC、基带、Wi-Fi、按键、充电器、DSP、别的、没说是谁）。
  - 用电池时：电量从几到几、用了百分之几、每小时百分之几、照这个速度一天百分之几；用了多少 mAh、平均多少 mA（电量计有 `charge_now` 时由它前后的差算，6T 的 bq27411 有；没有时是各行读到的 `current_now` 的平均，那是醒着时读的，偏高，表头写明用的哪个）和满电量；挂起占用电池时间的百分之几。
  - 每小时一张表（按墙上的整点；一段跨整点时，时间和电量按它在每个小时里的长短分，计数算进这段结束的那个小时）：记了几分钟、用电池还是外接电源（`battery`、`external`、`both`）、整点前最后读到的电量、用了百分之几、mAh、mA、挂起占百分之几、亮屏几分钟。
  - 每小时的唤醒一张表：醒来几次（被两类东西一起叫醒的在两类里各算一次）、挂起被取消几次、按类分的次数、基带和 Wi-Fi 的中断数（`/proc/interrupts` 按名字分类，同 §5.1 的表）、Shell 熄屏时的定时器（唤醒审计，§3「熄屏时谁叫醒 CPU」）、推送心跳、推送、应用的网络唤醒。
  - 内核的唤醒源：这段时间每个的叫醒次数、每小时几次、事件数、持有时间、类别，前 15 个；别的唤醒：Shell 熄屏时的定时器时刻和主循环的事件、推送心跳（pushd 网关连接上的每一行）、推送、基带和 Wi-Fi 的中断（各列最多的三个中断）。
  - 按应用的网络唤醒：给它的推送、它自己的连接上来了数据叫醒它、系统为它自己连接的心跳单独醒的次数（[21](21-push.md) §8；搭别的唤醒的心跳不算），每小时几次，多的在前。
  - 开机以来（读的那一刻内核的计数）：开了多久、挂起多久占百分之几；`suspend_stats` 的成功、失败和最后一次失败；电池现在的电量、电压、`current_now`、`charge_now` 和满电量、温度、插没插电；s2idle 驻留、`qcom_stats`；现在持着的唤醒源；开机以来叫醒最多的 15 个唤醒源。
  - Shell 现在：这台手机挂不挂起、现在为什么醒着；推送连着没有、心跳多久一次、上一次在多久以前；这次熄屏以来的唤醒审计；每个应用自己的连接一天里的唤醒（设置 › 电池的那几个数）。
- **存下**：文字和原始文件一起打成 `standby-<时刻>.zip`，存在开发者目录（设备上 `/var/lib/phone/dev/`，0600），回答的最后一行说存在哪（`saved … (N bytes)`；空间不够时文字照样给，说没存成）。压缩包里：`standby.txt`（同一份文字）、同一段时间的 `phone-powerlog report`（`report.txt`，§5.1 的所有表）、电量日志 `power.jsonl`（有的话也有 `.1`）、`shell.json`（Shell 现在）、`raw/`：`/proc/interrupts` 和 debugfs 的 `wakeup_sources`、`suspend_stats`、`pm_genpd_summary` 整个文件，`/sys/class/wakeup`、`/sys/power` 和它的 `suspend_stats`、各电源的 `uevent`、cpuidle（带 `s2idle/`）、`qcom_stats`、电源域的空闲状态按 `grep -H` 的样子各一个文件。不读 `/sys/power/wakeup_count`（唤醒事件还在处理时读它一直等），不跟符号链接。里面没有用户的东西：计数说的是应用、服务和硬件，和问题报告的 `power/` 一样。
- **Shell 记进电量日志的计数**（2026-12-05 起；键以 `sh.` 开头，从 Shell 起来时数起，Shell 起来的那一行算从 0 数，`TestStandbyRestartAndCharger`）：`sh.timers`、`sh.events`（熄屏时 Shell 的定时器到期的时刻和主循环的事件，唤醒审计的累计，亮屏时不数）、`sh.push.beats`（pushd 网关连接上的行，`window` 事件）、`sh.push.msgs`（推送）、`sh.net.<应用>.push`、`.data`、`.beat`（上面按应用的网络唤醒）。挂起那一行带上它们（在主循环上取），醒来那一行照抄（睡着时 Shell 什么都不数），所以不多写。旧的读法把它们当普通的计数，`phone-powerlog report` 的表不变。
- **电脑上**：`phone-powerlog standby [-hours N] [-until 时间] [-state-dir 目录] [文件…]` 打同一份报告里日志的部分（没有「开机以来」和「Shell 现在」：电脑上读到的会是电脑的内核），默认到日志的最后一行，读拷下来的 `power.jsonl`（问题报告和待机报告的压缩包里都有）。
- **测试**：`hal/powerlog` 的 `TestStandbyNight`（三小时的样例，每个数手算：跨整点的段按比例分到两个小时，RTC 和基带各叫醒一次、一次挂起被取消，s2idle 驻留 90 %、aosd 50 %，推送心跳、推送、两个应用的网络唤醒）、`TestStandbyRestartAndCharger`（Shell 重启后计数从 0 算，读法不改时算成 8 不是 13、失败；没有 `charge_now` 时用 `current_now`；一小时里插过电是 `both`、全插着是 `external`）、`TestStandbyNowAndRawFiles`（假的 6T 那样的 sysfs、procfs、debugfs：开机以来那一节、原始文件，不读 `wakeup_count`、不跟符号链接）；Shell 的 `TestDevStandbyReport`（没有 phone-bringup 的镜像、不是 root 时拒绝；bring-up 镜像上的 root 拿到文字和存下的压缩包，文件名、权限、压缩包里的文件）、`TestPowerLogShellCounters`（推送、推送心跳、应用的网络唤醒和唤醒审计进日志，搭别的唤醒的心跳不算，醒来那一行不重复）；`devctl` 的 `TestCheck`、`TestCallStandbyReport`（文字比一行回答长，跟在回答后面），`phone-dev` 的 `TestStandbyReport`，`phone-powerlog` 的 `TestStandby`，`kario device` 的 `TestDeviceTools`；自测「开发者模式：……问题报告、待机报告……」多了 `dev standby-report -hours 2` 和删掉存下的压缩包（`dev-rm standby-*.zip`），开发机 ✓（2026-12-05；开发机不挂起，没有电量日志，打的是「开机以来」和「Shell 现在」）。
- **未上真机**：6T 上一夜跑出来的数对不对、bq27411 的 `charge_now` 一小时里够不够细（1 mAh 一格，每小时 30 mA 也有 30 格，**推断**够）、debugfs 和 `qcom_stats` 在不在、bring-up 镜像上 root 是不是拿得到（[39](39-oneplus-6t.md) §14.19 第 2 项，报告 018 的一夜）。QEMU 上没跑（模拟器不挂起，日志部分是空的；开发者模式的用例要模拟的数据线）。

## 6. 时钟：RTC 的唤醒闹钟和关机期间的时间

> 状态：单元测试 ✓（不联网重启后的时间、不早于镜像的日子：2026-11-30，§6.2）；6T 上 `phone-clock show` 说 RTC 只读（报告 008、009），偏移和不联网重启后的时间**未上真机**（6T 上要查的见 [39](39-oneplus-6t.md) §14.10）。

RTC（实时时钟）是 PMIC 或 SoC 里关机时也在走的计数器：开机时内核按它设系统时钟（`CONFIG_RTC_HCTOSYS`），挂起时它的唤醒闹钟叫醒手机（§3）。各块板子的 RTC 不一样，所以写在主板配置的 `[rtc]` 里（[24](24-sku-framework.md) §1、§2），经 `sku.json` 的 `rtc` 交给 Shell、`hal/pm` 和 `phone-clock`（`hal/rtc`）：

| 字段 | 默认 | 意思 |
|------|------|------|
| `read_only` | `false` | 设不进去：`RTC_SET_TIME` 失败（一加 6T 的 PMIC RTC 在主线上报 `ENODEV`）。设时间时不写它 |
| `offset` | `false` | 系统时间存成相对这个只读 RTC 的偏移，开机按 RTC 加偏移设时钟；只能和 `read_only = true` 一起写 |
| `alarm` | `relative` | 唤醒闹钟怎么写：`relative` 是 `+N`（从 RTC 自己的时间起 N 秒，哪种 RTC 都对）；`absolute` 是唤醒时刻本身，只在 RTC 和系统时钟一致（能设、设时间时一起写）时对，只读的 RTC 不能这样写（6T 上它曾让闹钟落到 57 年以后） |

现有的板子：一加 6T 是 `read_only = true`、`offset = true`；一加 6（同一颗 PMIC）和红米 Note 4X（PM8953，同一个驱动）照它写，标在 `unverified` 里；QEMU 的 pl031 能设，写明 `read_only = false`；两块骁龙模块板没写（默认能设），到了板子上再定（[41](41-design-gaps.md) §11）。偏移在能设的 RTC 上也对，拿不准的板子写 `offset` 不会错。

**能设的 RTC**（hwclock 的做法）：Shell 设了时间（手动、网络时间 NITZ）以后写 RTC，经 systemd-timedated 设的由 timedated 自己写（手动设的经它；NITZ 只在自动时间开着时来，这时 NTP 也开着，timedated 不接 SetTime，Shell 就直接设系统时钟、自己写 RTC）；NTP 同步时内核每 11 分钟自己写（`CONFIG_RTC_SYSTOHC`）；关机时 `phone-clock save --if-synced` 在 NTP 同步着时再写一次。开机时内核按它设时钟。

**只读的 RTC**，照 Android 的做法存偏移：

- 偏移是系统时间减 RTC 的时间（毫秒），存在持久区的 `/var/lib/slots/rtc-offset.json`（`offset_ms`；量的时刻 `at`；谁设的时间 `by`：`user`、`network`、`ntp`、`save`），恢复出厂设置不清它：时钟是手机的，不是用户的数据。RTC 只按整秒走，量的时候一直读到它跳秒，那一刻它正好是那一秒，误差是轮询间隔（5 毫秒），不是一秒。
- 什么时候量：Shell 设了时间（设置里手动设、telephonyd 报的 NITZ）以后马上量；自动时间开着、NTP 同步着（timesyncd 的 `/run/systemd/timesync/synchronized`）时每 5 分钟核对一次，和存着的差出 0.5 秒以上才重存（RTC 的晶振和 NTP 之间的漂移）；量的时候又设了时间，就再量一次。关机时 `phone-clock save --if-synced` 在内核说 NTP 同步着时（`adjtimex`：`STA_UNSYNC` 清着，误差界小于 16 秒；手动设过时间就不算）再核对一次。别的办法改的时间（SSH 上 `date -s`）不存，要存就跑 `phone-clock save`。
- 开机：`phone-clock.service`（kario-system 里的 `phone-clock restore`）在 `sysinit.target`、`time-set.target` 和 systemd-timesyncd 之前跑，带默认依赖的服务（Shell、telephonyd）起来时时间已经设好：时钟是 RTC 的秒加半秒（不知道读在这一秒的哪儿）加偏移。RTC 的驱动可能是模块（Nura 的 6T 内核里 rtc-pm8xxx 是 `=m`；Kario 的 6T 内核把它编进了内核，[39](39-oneplus-6t.md) §8.3），udev 加载它、它注册时内核按 RTC 的数设一次时钟（`CONFIG_RTC_HCTOSYS`），在那之前设的时钟会被拨回 1970：所以它排在 udev 的冷插（systemd-udev-trigger）之后，先等 RTC 出现、内核按它设过时钟（`hctosys` 是 1；最多等 15 秒，内核不做这一步时 1 秒后接着走），再设。RTC 加偏移早于量偏移的时刻，说明 RTC 掉过电、从头数了，偏移不再对，时钟不动（交给 timesyncd 存的时间和网络），日志写明；早于镜像的日子（§6.2）同样不动；已经对了（差不到 1 秒）也不动。不联网重启后时钟的误差是偏移上次存下以来 RTC 自己的漂移（NTP 同步着时存的偏移最多差 0.5 秒），加上读 RTC 不知道在这一秒哪儿的半秒。
- 没有偏移时（新手机、RTC 掉过电）：开机是 RTC 自己的数（6T 是 1970 年加几天），systemd 拨到它编进去的日子，`phone-clock` 再拨到镜像的日子（§6.2），systemd-timesyncd 把它拨到上次存的时间（更晚的话），等 NTP 或 NITZ 给出时间。
- 自测的时间步进（`timeshift`、模拟的挂起）动的是 Shell 自己的时钟偏差（`clockSkew`），不是系统时钟，碰不到 RTC 和偏移。

**时钟归谁**：只有拥有时钟的系统设它（`hal/rtc` 的 `Ours`）：root、不在 chroot 里（根目录和 1 号进程的不是同一个）、环境里没有 `PHONE_CLOCK=host`。chroot 套件（[24](24-sku-framework.md) §6.2）进 chroot 的每个命令都带 `PHONE_CLOCK=host`：那里的时钟是 Nura 的，Shell 不设时间、不开关 NTP（镜像里有 timedated，系统总线却是 Nura 的）、不写 RTC、不存偏移，设置里也不出「设置日期和时间」，日志里写一行；套件的 `setup` 照构建机的时钟设手机的。刷了整机，Kario 拥有时钟：是它自己的服务（`phone-clock`、面板上的 Shell）的；套件在整机上跑测试（`--whole`）时同样给每个命令带 `PHONE_CLOCK=host`，测试里的 Shell 不动它。

`phone-clock show` 列出镜像的日子、板子的 RTC、它的时间（`since_epoch`）、内核开机时按没按它设时钟、系统时钟、NTP 同步没有、存着的偏移和 RTC 加偏移离系统时钟多远。内核那边的办法（设备树的 `allow-set-time`，或者 PMIC 的 SDAM 里放偏移的 nvmem 单元）和 6T 为什么不用，见 [39](39-oneplus-6t.md) §11.2。

### 6.1 刷机后第一次开机：网络一通就校时

> 状态：主机测试 ✓（拿掉改动就失败），模拟器自测 ✓（2026-11-29，[13](13-prototype.md)「刷机后第一次开机的时钟（设备）」；旧的 `dbg0` 文件上失败）；**未上真机**（6T 上要查的见 [39](39-oneplus-6t.md) §14.10）。

报告 011（2026-11-29，6T 的试用镜像 bd0a31d）：刷机后第一次开机，时钟停在 2026-03-13 约 10 分钟，直到插上 USB 线、控制台链路 `dbg0` 有了载波，systemd-timesyncd 才去校时；这期间账号的验证码、XTRA、BeaconDB 的 TLS 都说证书「还没生效」。机制（Yocto wrynose 的 systemd 259.5，源码在构建机的下载目录里，提交 `b3d8fc43`）：

- **开机时的时钟**：没有偏移（新手机）时 6T 的 RTC 从 1970 年数起，systemd 把时钟拨到编进去的日子 `TIME_EPOCH`：oe-core 的 systemd 配方开着 `set-time-epoch`，取 systemd 源码的 `SOURCE_DATE_EPOCH`，259.5 是它的提交日 2026-03-13；`/usr/lib/clock-epoch` 被可复现构建压回 2018-03-09，不起作用。timesyncd 没存过时间（`/var/lib/systemd/timesync/clock`），也就停在这一天。
- **timesyncd 什么时候试**：启动时，和 `/run/systemd/netif/links/` 里的文件每换一次（inotify）时，它问 `network_is_online()`（`src/libsystemd/sd-network/network-util.c`），在线才联系服务器（`src/timesync/timesyncd-manager.c` 的 `manager_network_event_handler`）。在线是：networkd 的 `/run/systemd/netif/state` 里 `ONLINE_STATE` 是 `partial` 或 `online`；没有这一行时猜：任何一条链路有载波、任何一条链路有地址；是 `offline` 就不在线，不再猜。
- **networkd 的 `ONLINE_STATE`**（`src/network/networkd-state-file.c` 的 `manager_save`、`networkd-link.c` 的 `link_update_operstate`）：只数有 `.network` 管着、`RequiredForOnline` 是 yes（不写就是 yes，`networkd-network.c`）的链路：都在线是 `online`，有在线也有不在线是 `partial`，只有不在线是 `offline`，一条也没有就不写这一行。`Unmanaged=yes` 的链路没有 `.network`（`link_enter_unmanaged`），不数，它的载波和地址照样进全局的 `CARRIER_STATE`、`ADDRESS_STATE`：iwd 管的 Wi-Fi（`05-kario-wlan.network`）就是这样。Shell 写的移动数据（`cellnet.go`）和 VPN 的文件写着 `RequiredForOnline=no`，也不数。
- **原来的 bring-up 镜像**：`dbg0` 的 `10-phone-bringup.network` 没写 `RequiredForOnline`，它是唯一算数的链路；拔着线它没有载波，全局是 `offline`，Wi-Fi 和移动数据通了 timesyncd 也不试。011 的日志：Wi-Fi 15:38 连上，15:45 插线后 `dbg0: Gained carrier`，timesyncd 同一秒 `Network configuration changed, trying to establish connection`，25 秒后同步。
- **日常镜像**（没有 `dbg0`）：没有算数的链路，走猜法，iwd 给 Wi-Fi 配好地址、networkd 给移动数据的链路配好地址时 timesyncd 就试。但试失败以后它等自己的间隔：解析失败时连试 10 次后等 30 秒，解析到了而服务器不回答时从 32 秒翻倍到 2048 秒；正在试的时候网络又变了，它不再看（`manager_connect`、`manager_is_connected`）。iwd 先配地址、再把 DNS 交给 resolved，地址叫醒的那一次可能还解析不了；6T 的 `rmnet_ipa0` 开机就有载波和 IPv6 链路本地地址，没有数据时猜法也算在线，timesyncd 可能早已在退避里。

改动：

- `10-phone-bringup.network` 写 `RequiredForOnline=no`：它连的是电脑，不是手机上网的路。Shell 的 USB 共享链路（`10-kario-usb.network`，同样只连电脑、不给路由）也写上。这样哪个镜像都没有算数的链路，在不在线由 Wi-Fi 和移动数据的载波和地址定，不看 USB 线。`scripts/yocto-check.py` 查层里每个 `.network` 都是 `Unmanaged=yes` 或 `RequiredForOnline=no`，`TestShellLinksNeverHoldOnline` 查 Shell 写的。
- 开机以后还没同步过（没有 `/run/systemd/timesync/synchronized`）时，网络一变（netlink 的链路、地址、路由消息停下 2 秒后，或 telephonyd 报数据连上、断开；`netwatch.go`，设备上跟着 Shell 的 timesyncd 起）Shell 就让 systemd 重启 timesyncd（`TryRestartUnit`：只在它跑着，即自动时间开着时），最多 10 秒一次：刚起来的 timesyncd 在线就马上试，不等退避。同步过以后不再管。日志一行 `network time: the network changed before the first synchronisation since boot: timesyncd restarted`。
- 不用 `REPRODUCIBLE_TIMESTAMP_ROOTFS` 或 `clock-epoch` 把最早的时间提到构建的日子：它们是根文件系统里每个文件的时间戳，改了镜像不可复现、OTA 增量变大。最早的时间后来另用一个文件做了（§6.2）；它代替不了校时，构建以后签发的证书照样「还没生效」。TLS 的检查不放松。NITZ 照旧在 NTP 没同步时设时钟（上面）。

测试：`scripts/yocto_check_test.py` 的 `NetworkOnline`（旧的 `dbg0` 文件上失败），`shell/firstclock_test.go` 的 `TestShellLinksNeverHoldOnline`（旧的 USB 共享文件上失败）、`TestNTPNudgedUntilFirstSync`、`TestFirstClockNTPServer`；模拟器自测「刷机后第一次开机的时钟（设备）」：`dbg0` 是一对 veth（另一头关着，没有载波），由镜像自己的文件配置（模拟器的镜像也装 `phone-bringup-network`）；模拟器的 eth0 交出 networkd 并关掉；时钟拨回 120 天，timesyncd 没有存的时间，服务器是自测在测试热点地址上的 NTP 服务器；连上热点后 20 秒内时钟要对。模拟器的热点是同一台机器的第二个射频，它的地址在连上以前就在本机，所以这个用例查的是 networkd 不再因为没载波的 `dbg0` 说离线，而不是连上那一刻的先后。

### 6.2 不早于镜像的日子；时钟慢了不说成连不上

> 状态：单元测试 ✓（2026-11-30，拿掉改动就失败）；**未上真机**（6T 上要查的见 [39](39-oneplus-6t.md) §14.10「时钟」第 7 步）；镜像里有没有 `image-date.txt` **未验证**（这次没有构建镜像）。

一加 6T 的 PMIC RTC 在主线上设不进去（[39](39-oneplus-6t.md) §11.2：设备树没有 `allow-set-time`、偏移单元和 `qcom,uefi-rtc-info`，`set_time` 返回 `-ENODEV`），所以不联网重启后的时间靠 §6 的偏移：只要偏移存过一次，开机就是 RTC 加偏移。这一节补两件事：没有能用的偏移时时钟也不早于镜像的日子；时钟慢了时 Shell 不把 TLS 的错说成连不上。

- **镜像的日子**：`tools/sku.py gen` 在 `source.txt` 旁边写 `share/phone/image-date.txt`（`hal/rtc` 的 `ImageDateFile`，一行 RFC 3339 的 UTC 时间，`phone-sku` 装进镜像）：镜像是一个没有改动的提交时取那个提交的提交时间，同一个提交每次构建都一样，镜像照样可复现，OTA 增量只多这一个小文件；有改动的树（或者不是 git 树）取生成文件的那一刻。手机上的真实时间不会比它早。它比真正的构建时间早（发布从提交到构建的那段），不会晚。
- **开机**（`phone-clock restore`）：先照旧按 RTC 加偏移设时钟，RTC 加偏移早于镜像的日子（旧镜像下存的偏移，RTC 后来又从头数过）时不设，日志写 `before the image's date: the offset no longer holds`。然后不论哪块板子，时钟还早于镜像的日子（没有偏移、偏移不再对、能设的 RTC 掉过电、没有 RTC）就设成镜像的日子，日志 `the clock was …, before the image's date: set to it, …`；能设的 RTC 先等它注册（同 §6），免得内核注册 RTC 时又按它的数拨回去。它在 timesyncd 之前跑，timesyncd 起来后再拨到它存的时间（更晚的话）。镜像里没有这个文件（之前构建的镜像）时日志写 `the image has no date`，不设。`phone-clock show` 第一行是镜像的日子。
- **NITZ**：早于镜像的日子的网络时间（有的网络发默认日期）Shell 不拿来设时钟，日志写 `clock: the network's time (NITZ) … is before the image's date`。手动设时间不受它限（照旧是 2020 到 2099 年）。
- **时钟慢了不说成连不上**：TLS 说证书「还没生效」时（Go 的 `x509.CertificateInvalidError`，原因 `Expired`，手机的时钟早于证书的 `NotBefore`），是手机的时钟慢了：证书生效的时刻就是签发的时候，真实的时间不会比它早，网络和服务器都是通的。Shell（`clock.go` 的 `clockBehind`）这时说「手机的日期不对，服务器的证书还没生效：联网对时，或在「设置 › 日期和时间」里设置」，不说「连不上服务器」：用验证码或密码登录 Kario 账号、CardDAV 账号（`accountCodeText`、`signInText`），账号同步失败时设置里账号的那一行（问题 `clock`；日志照旧是 TLS 的原话），防盗锁查绑定。证书过期了（时钟晚于 `NotAfter`）、没人签的证书、真连不上的服务器照旧说连不上。TLS 的检查不放松。
- **还没做**：应用自己发的请求（商店的目录「连不上商店：…」、天气；浏览器的网页视图已经有自己的一页「网站的证书与手机的日期不符」）和服务自己发的（BeaconDB、XTRA）还是各说各的；状态栏和通知里没有「时钟不对」的提示；RTC 的漂移率没有估（两次 NTP 之间偏移变了多少），不联网关机很久时误差照晶振的漂移涨。

测试：`hal/rtc` 的 `TestRestoreNeverBeforeTheImage`、`TestImageDate`；`programs/clockcmd` 的 `TestNeverBeforeTheImage`（旧代码上失败：时钟留在原处）和 `TestRebootWithoutNetwork`（不联网重启：NTP 同步着关机，RTC 自己走 10 分钟到 30 天、快或慢 11 ppm，开机后时钟离真实时间不超过每天 1 秒加半秒；旧代码上也过，它写下的是 §6 已有的行为）；`shell/clockbehind_test.go` 的 `TestClockBehind`、`TestSignInWhenTheClockIsBehind`、`TestAccountSyncWhenTheClockIsBehind`、`TestNITZNeverBeforeTheImage`、`TestSKUImageDate`（中间三个旧代码上失败：说的是「连不上服务器」，NITZ 设了早于镜像的时间）；`tools/sku_test.py` 的 `test_the_image_date`。测试里的 HTTPS 服务器的证书两天以后才生效，就是时钟慢了的手机看到的样子。没有加模拟器自测：QEMU 的 pl031 能设，偏移那条路在模拟器上不走（§6），重启也不在一次自测运行里。

## 7. 电源键、系统的 logind、看门狗和关机

> 状态：电源键归 Shell 在 QEMU 上 ✓（「电源键」用例；镜像不带下面的 logind drop-in 时，按下后 logind 让模拟器关机，2026-11-24）；连按电源键（面板一次换一回、最后跟着最后一下）在开发机（单元测试、自测）和 QEMU 上 ✓（2026-11-25），**未上真机**；电源菜单（电源键短按关掉它，只有电源键和音量键时用它们回答，熄屏时关掉）在开发机上 ✓（单元测试、自测，2026-11-25），6T 上打开时选着「取消」、短按电源键只关掉菜单 ✓（报告 007），用音量键回答**未上真机**（6T 的触屏算能按 OK）；放大镜开着时电源菜单不放大、熄屏取消放大、只有触摸屏能选时不放大（2026-12-05，下面「放大镜和电源菜单」）在开发机上 ✓（单元测试、自测），**未上真机**；设备属性不经 Go 的文件对象、循环的看门狗：单元测试 ✓（2026-11-25），**未上真机**；看门狗、关机和电源键唤醒 6T 上 ✓（[39](39-oneplus-6t.md) §16.9，2026-11-24；还要查的见 §14.10）。

- **电源键和盖子归 Shell**：电源键按一下熄屏或点亮、长按开电源菜单，整机什么时候挂起，都由 Shell 定（§1、§3，`shell/keys.go`、`shell/sleep.go`）。键由渲染器读：phone-paint 的输入助手打开每个有回车、电源键或音量键的输入设备（gpio-keys、PMIC 的电源键），电源键交给 Shell（[23](23-renderer-protocol.md)）。systemd-logind 也读这些设备（udev 给有键或开关的输入设备打 `power-switch` 标签），它默认按电源键关机、合上盖子（霍尔传感器的 `SW_LID`，6T 的磁吸保护套）挂起。镜像里的 drop-in（`systemd-conf` 的 bbappend 装的 `/usr/lib/systemd/logind.conf.d/50-phone.conf`）把 systemd 259 认的电源、重启、挂起、休眠键（短按和长按）和三种盖子的处理都设成 `ignore`，`IdleAction=ignore`；Shell 不用拿 logind 的抑制锁。chroot 套件跑在 Nura 上，那里的 logind 是 Nura 的，`shell-start` 照旧用 `systemd-inhibit`/`elogind-inhibit` 挡住它（[24](24-sku-framework.md) §6.2）。
- **短按和长按**：渲染器读电源键（phone-paint 的 `PowerKey`）：没到长按时间就松开是短按，松开时才报（带按了多少毫秒 `ms`）；按住到长按时间、内核也说它还按着，就是长按（电源菜单），之后松开不再报；自动重复只是「还按着」，不算别的。没看到松开（设备重新打开、事件缓冲溢出）时，到了长按时间先问内核（`EVIOCGKEY`）：内核说已经松开，就算一次短按，不出电源菜单；再按下就从头算，键不会一直算「按着」。长按时间是设置 › 辅助功能 › 按键 › 长按时间（默认 600 ms，别的键也是它），电源键不短于 500 ms：Shell 在 `keys` 消息里给 `power_long`（[23](23-renderer-protocol.md) §3）。600 ms 照旧：和九宫格、挂断键（没有电源键的机型它就是电源键）的长按一样；比安卓的 500 ms（`config_globalActionsKeyTimeout`，长按出电源菜单）稍长，慢一点的点按也还是点按；现在的手机大多让长按侧键唤起语音助手（iPhone、近几年的 Pixel 和三星默认如此），关机菜单改成侧键加音量键一起按住，Kario 没有语音助手，长按就是电源菜单。
- **电源菜单**（`shell/keys.go` 的 `openPowerMenu`，6T 上 ✓：报告 007、009）：依次是「取消」「关机」（数字键 1）「重启」（2）「打开/关闭飞行模式」（3），打开时选着「取消」，所以 OK 不会一下关机。菜单开着时短按电源键：
  - **只有电源键和音量键**（接着的输入设备都按不出 OK，渲染器在 `input` 消息里报的 `ok`，[23](23-renderer-protocol.md)；没有触屏、也没接键盘的板子就是这样，触摸屏算能按 OK）：音量键移动选中项（上一项、下一项，不调音量），短按电源键选中选着的那一项：没动过就是「取消」，菜单关掉；音量下键一下到「关机」再短按就关机。菜单的第一行写着「音量键移动 · 电源键选择」。
  - **接着能按 OK 的键盘、鼠标或触屏、带键盘的机型**（QEMU、九宫格和全键盘的板子、6T）：短按电源键只关掉菜单，不管选着哪一项，所以从菜单里电源键永远关不了机；用 OK、数字键选，返回或挂断键关掉；音量键照常调音量。没有单独电源键的机型（挂断键兼作电源键）按一下挂断键也只关掉菜单，不回待机（通话中照旧关掉菜单并挂断）。
  - **点屏幕选「关机」「重启」**（2026-11-27，报告 008；6T 上 ✓：报告 009 点「关机」再确认，机主的现场报告里有 `power menu: reboot tapped; asking again`）：点了不马上关，再问一次「要关机吗？」「要重启吗？」，对话框的按钮大，点「关机」（「重启」）才做，「取消」或返回不做；屏幕熄灭时这个对话框和菜单一起关掉。用键选（音量键加电源键、OK、数字键 1、2）照旧马上做。为什么：6T 上菜单一行约 5 mm 高，「重启」紧挨在「关机」下面，点一下就选中；报告 008 里点了「关机」，手机却走了 `systemd-reboot`（§10「从电源菜单关机」）。Shell 记的 `power: poweroff`、`power: reboot`、`power menu: … tapped; asking again` 现在也进 journal（`journalctl -b -1 | grep 'phone-shell: power'`），以前只写在 `/run` 的 `shell.log`，关机就没了。单元测试 `TestTouchPowerMenuAsksAgain`（拿掉这次的改动失败）。
  - 两种情况下关掉菜单的那一下都不算连按的第一下：紧接着再按一下就熄屏，不会打开快速选卡；屏幕还亮着。快速选卡（连按两下打开的卡片菜单）同样短按一下电源键就关掉。
  - 屏幕不管为什么熄灭（超时、电源键、面板没开成），电源菜单和快速选卡都关掉，亮屏时不再在那儿。盖子（霍尔传感器）logind 不管；只有 SKU 写了 `lid` 的翻盖，Shell 照渲染器报的盖子熄屏、亮屏（[24](24-sku-framework.md) §9.10.8），6T 保护套的霍尔传感器 SKU 不写，没人读。
  - 渲染器重启后 Shell 把输入设备从头数起（新的渲染器重新报每一个）。单元测试 `TestPowerMenu*`（6T 的 `input` 消息原样喂给 Shell）、`the_phones_buttons_cannot_press_ok`（phone-paint），自测「电源菜单」四个用例（`buttons-only on` 模拟只有电源键和音量键的手机，`power-key off` 模拟挂断键兼作电源键的板子）。
  - 每种机型（有电源键、挂断键兼作电源键、只有电源键和音量键；九宫格和全键盘）怎么打开电源菜单、选「关机」，见 [18](18-nokia-form-factors.md) §5.1 的「怎么关机」表。按住不会直接关机（决定：安卓长按也是出菜单，口袋里压住一个键不能把手机关掉）；按住十来秒的复位是 PMIC 的（下面「按住电源键不放会重启」）。
- **放大镜和电源菜单**（2026-12-05，`shell/a11y.go`、`shell/keys.go`、`shell/screen.go`；开发机上 ✓，**未上真机**）：机主在 017 上同时按了电源键和音量键，手机卡住，然后画面溢出屏幕，电源菜单里点「关机」没反应，只有重启才好。Shell 里电源键和音量键没有组合键：电源键是单独的输入设备（`pm8941_pwrkey`），两个音量键在另一个（gpio-keys「Volume keys」，主线的 `sdm845-oneplus-common.dtsi`），渲染器各读各的（`paint/src/kms.rs`，测试 `the_power_key_with_a_volume_key_is_no_shortcut`：电源键和一个音量键不管谁先、一起按住 0.1–3 秒，都只是电源键的短按或长按和那个音量键的调节）。两个音量键一起按下（哪怕只有 15 ms：握着手机按到音量键中间就两个都按下了）是辅助功能快捷方式，默认打开放大镜（[19](19-core-apps.md) §1.4）。三样现象都对得上（推断，6T 上**未验证**）：放大时每帧按 2 倍把整屏重画一遍再剪出焦点周围（开发机上 1080×2340、4.5 倍的一帧整屏 30 ms，放大 2 倍 150 ms、3 倍 310 ms，而且每一帧都是整屏），6T 上一秒只画两三帧，像卡住；画面围着焦点放大 2 倍，就是「溢出屏幕」；渲染器在放大时不报触摸（[23](23-renderer-protocol.md) §2 的 `touch`），点「关机」什么也不发生，没接键盘的 6T 上电源键又只关掉菜单；放大不存进设置，重启就没了。熄屏亮屏不改显示的模式、平面和 CRTC（`kms.rs` 的 `power` 用同一个模式、同一块缓冲，6T 只有 1080x2340 一种模式），不会画得比面板大。现在：
  - 电源菜单和问「要关机吗？」的对话框从不放大（帧里没有 `magnify`），渲染器照样接手指点；关掉以后页面还是放大的。单元测试 `TestTapThePowerMenuUnderTheMagnifier`（Go，照渲染器的规矩放大时不报点）、`no_touch_under_the_magnifier`（phone-paint）。
  - 屏幕熄灭（电源键、超时，什么原因都算）就取消放大，像安卓的全屏放大：按两下电源键就回到正常的画面。`TestScreenOffEndsTheMagnifier`。
  - 只有触摸屏能选的手机（没接键盘的 6T）上快捷方式不打开放大，提示「放大要接键盘：它跟着焦点走，放大时点屏幕不起作用」；放大开着时最后一个键盘断开，放大取消。`TestMagnifierNeedsAKeyboard`。
  - 没接键盘的 6T 上电源菜单照旧只靠手指点（像安卓），音量键调音量，电源键只关掉菜单：要是让它们也答，按住电源键加音量键时音量键的自动重复会在菜单打开以后移动选中项，再短按一下电源键就关机或重启。`TestPowerMenuSqueezedNoKeyboard`（连按三次电源键加音量下键，都不关机）。
  - journal 里记着 `phone-shell: a11y shortcut: the magnifier on (2×)`、`a11y shortcut: the magnifier stays off (no keyboard)`、`magnifier off (the screen went off)`，颜色反转、屏幕阅读器的开关也记。
  - 前三个 Go 测试拿掉这次的改动都失败。自测「电源菜单和放大」「放大要键盘」「放大时按实体电源键」（只在模拟器上）。真机上怎么试、出事时抓什么见 [39](39-oneplus-6t.md) §14.71。快捷方式要不要像安卓那样按住两个音量键几秒才算，等机主决定。
- **闹钟响着时**（`shell/keys.go` 的 `powerPressed`、`shell/cards.go` 的 `cardPickKey`、`shell/alarm.go` 的 `snooze`，2026-11-26）：短按电源键是稍后提醒，像安卓：闹钟声停，5 分钟后再响，提示「5 分钟后再响」，待机界面写「闹钟 HH:MM（稍后提醒）」；这一下不算连按的第一下（紧接着再按一下照常熄屏）。按住照旧打开电源菜单，闹钟在下面接着响，短按一下电源键关掉菜单，再短按才稍后提醒。没有单独电源键的板子挂断键就是电源键，按一下、按住都一样；板子有单独电源键时挂断键不动闹钟（以前在哪种板子上挂断键都不动闹钟，按住也不出电源菜单）。闹钟只能用 OK（或触屏点「停止」）停止，电源键、挂断键都不停止它。以前短按电源键走一般的路：亮着就熄屏，闹钟接着响（6T 没接键盘时停不了也稍后提醒不了）。音量键不变：闹钟和铃声用同一个音量（`applyVolumes`），响着时按音量键调的就是正在响的闹钟的音量；安卓的时钟让用户选音量键调音量、稍后提醒还是关闭（默认调音量），Kario 没有这个设置，不加。单元测试 `TestPowerKeySnoozesTheAlarm`、`TestEndKeyAsPowerKeySnoozesTheAlarm`（拿掉这次的改动都失败），自测「闹钟响时短按电源键」「闹钟响时按挂断键（没有电源键的机型）」；6T 上短按电源键稍后提醒、按住出电源菜单 ✓（报告 009）。
- **屏幕的开关一次一个**（`shell/screen.go` 的 `panelSync`）：屏幕亮不亮以 Shell 为准，按键改的是屏幕要的状态；面板的开关一次只向渲染器要一个，等它回答（`power` 的回答，带用了多少毫秒），再过 250 ms 才要下一个，中间按了多少下都只要最后要的那个，面板已经是那样就不要。所以连按十下，面板最多换一两回，最后和最后一下一致；以前每一下都直接发给渲染器，它排着队一个一个开关面板（面板每次要 2 秒时，停手以后还要开关 10 秒）。渲染器收到排在一起的几个 `power` 只照最后一个做，每个都回答；关、开面板以前等正在翻的页完成（最多 0.5 s），来晚的翻页完成事件只算那一页的（以前算成下一页的：下一帧画进了还在屏上的缓冲，下一次翻页报 `EBUSY`，之后一直原地画）；开了面板以后翻一页验证，0.5 s 里没完成，回答里带 `warn`（命令模式的 DSI 面板没起来时不完成翻页），Shell 把面板关掉再开一次（只一次，背光等第二次开好再亮，日志 `panel: on …; turning it off and on again`；第二次还是这样就记下、照样亮背光）：2026-11-22 挂起以后黑屏，手动再做一次模式设置就好了，这是自动做的同一步（`TestPanelOnWithAWarningOffAndOnAgain`，**未上真机**，[39](39-oneplus-6t.md) §16.12）。背光等面板开了再亮：渲染器回答以前不写背光（6T 的背光归面板驱动，面板关着、正在上电时写它，和面板的上电过程抢 DSI，也会先照出面板里的旧内容）；2 秒没回答只记一行日志，照样不碰背光（渲染器卡在面板的上电里时，写背光会把 Shell 也卡住），回答来了再亮，渲染器重启了也亮。面板没开成（渲染器报 `set_crtc` 的错），Shell 再要一次；还不行，Shell 的屏幕也算灭（和面板一致），日志写明，下一次按键从头再试。关不成同样再要一次，还不行就不再要，等屏幕要亮。渲染器卡在内核里不回答时 Shell 照常答键，它从不等渲染器。单元测试 `TestPanel*`、`TestBacklightWaitsForThePanel`（假的渲染器每次开关 0.02–2 秒，按要求失败），自测「电源键连按」。
- **日志**：每一下电源键（`power key: short press (held 95 ms): screen off (the panel on)`）、屏幕的开关（`screen off (power key)`）、面板的每次请求和回答（`panel: asking the renderer to turn it off`、`panel: off in 180 ms`）和 `sleep:` 那几行，Shell 写进 `/run/phone/shell.log`，整机上也写进 journal（`journalctl -b -u phone-display -o short-precise`，强制重启以后还在）；渲染器写按下、松开和判断（`phone-paint: power key down`、`phone-paint: power key up: short press (95 ms)`）、面板每次开关用了多久（`phone-paint: panel off in 180 ms`），在 `/run/phone/gui.log` 和同一个 journal 里。真机上怎么抓见 [39](39-oneplus-6t.md) §14.10。
- **Shell 的循环不卡在 sysfs 上**：`hal/` 读写设备属性（电源、背光、通知灯、光线传感器、振动、挂起）都经 `hal.ReadAttr`、`hal.WriteAttr`，直接用系统调用，不经 Go 的文件对象。Go 打开文件时把 epoll 收的文件都设成非阻塞、挂到自己的轮询器上，sysfs 的属性 epoll 也收；驱动对读或写答 `EAGAIN`（PMI8998 充电器认充电器那几百毫秒里的 `usb_type`；设备拒绝挂起时的 `/sys/power/state`），Go 就等这个文件「可读」，sysfs 的属性从不这样通知，于是一直等下去。2026-11-25 6T 上 Shell 就这样停住了：屏幕亮着，按键、超时都没反应，日志停在 `screen on (key)`（[39](39-oneplus-6t.md) §16.11）。现在 `EAGAIN` 和别的错一样马上返回。
- **循环的看门狗**（`shell/loopwatch.go`，面板上的 phone-shell）：Shell 做的事都在一个循环里，循环里一个调用不返回，一切都停，以前一行日志也没有。现在循环每秒跑一次心跳，5 秒没跑到就记一行，写明循环的 goroutine 停在哪（运行时报的状态和调用，里层在前）和有多少键在等它，例如 `loop: has not turned for 5s; the loop's goroutine [IO wait] poll.(*FD).Read < … < power.Read < shell.(*Core).power < …; 2 keys from the renderer waiting; the last power key 3s ago`；转回来再记 `loop: turned again after 12s`。电源键一到（循环处理以前）就记一行 `power key: from the renderer: short press (held 95 ms)`，循环停着也看得出键到了 Shell。别的键只计数（打字的内容不进日志）。这些行和上面的一样也进 journal。
- **按住电源键不放会重启**（6T，2026-11-25 用户看到的，[39](39-oneplus-6t.md) §16.11）：这是 PMIC 自己的复位（PON 的 KPDPWR S2 复位：按住超过 S1 加 S2 的时间就复位），不是 Kario 做的（推断）：logind 不管电源键（上面的 drop-in），渲染器每次按住只报一次长按、之后不再报，Shell 只在电源菜单里选了「重启」才重启，运行时看门狗关着（板子只设了重启时的）。时间是引导程序设的：主线的 pm8941-pwrkey 和设备树都不设 S1、S2（Android 的下游驱动按设备树设）。Kario 不改它：手机卡死时靠它重启，和 Android 的强制重启（按住约 10 秒）一样。6T 上按住约 12 秒开始重启（报告 007，用户估的），没量准；怎么量见 [39](39-oneplus-6t.md) §14.10。
- **自测怎么按真的电源键**：自测的渲染器是无头的，不读键，所以 `button power` 这一步自己读内核里有 `KEY_POWER` 的输入设备（`hal/input`），在输出上打请求 `PHONE-SELFTEST-PRESS: power <n>` 请人按（控制台文件的一行，没按下就隔 3 秒再说一遍，[40](40-testing.md) §2），照渲染器的规则判断短按、长按（`powerHold`，Go 的单元测试 `TestPowerHold`）交给 Shell，等它松开；`button-burst power <次数> <间隔 ms>` 请人照间隔连按，每一下来了就交给 Shell。QEMU 上由 `yocto/qemu-selftest.sh` 起的 `yocto/qemu-buttons.py` 看着控制台，每个请求从 QEMU 监视器发一次 `system_powerdown`，再说一遍的不再发（连按的请求照次数和间隔发；内核的行落在里面时拼回来，拼不回来的不按、报出那一行；只认自测自己打的行，别的行引用它不算，比如开机自测的心跳每 30 秒引用一次运行的最后一行，`yocto/qemu-buttons-test.py`）：virt 机器的电源按钮在它的 PL061 GPIO 上，设备树里是 gpio-keys 的 `KEY_POWER`（QEMU 的内核为此加了 `CONFIG_GPIO_PL061`、`CONFIG_KEYBOARD_GPIO`，`phone-power-sim.cfg`），每次按下 100 ms。用例「电源键」「电源键连按（实体电源键）」只在 `PHONE_SELFTEST_BUTTONS` 列着 `power` 的运行里跑（`require-button power`，QEMU 的开机自测设它）：待机时按一下熄屏，5 秒后系统还在，再按一下亮屏；150 ms 一下连按十下、五下、一下。像素界面的 QEMU 检查（`make yocto-gui`，`yocto/qemu-gui-drive.py`）用面板上真的 phone-paint：电源按钮按住 0.9 s 出电源菜单，150 ms 一下连按十下、五下、一下，每一下 Shell 都只收到一次、都是短按，屏幕和面板最后是亮、灭、亮（`PHONE-GUI-POWER` 几行）。
- **看门狗**：systemd 默认在重启时用硬件看门狗（`RebootWatchdogSec=10min`）：PID 1 交给 systemd-shutdown 时设上它，systemd-shutdown 一路喂到最后的 `reboot()`，不解除。驱动收不下这个超时时 `WDIOC_SETTIMEOUT` 返回 `EINVAL`，systemd（259 和 261 都是这样）随即解除看门狗，这次重启就没有看门狗。所以看门狗按板子写（`[watchdog]`，[24](24-sku-framework.md) §2），phone-sku 装成 `system.conf` 的 drop-in（`/usr/lib/systemd/system.conf.d/50-phone-watchdog.conf`），没写的板子照 systemd 自己的。骁龙 845 的 APSS 看门狗（`qcom_wdt`，`qcom,kpss-wdt`，接 32764 Hz 的睡眠时钟）计数器是 20 位，最长 `0xfffff / 32764` = 32 秒，内核只拒绝比这长的（`watchdog_timeout_invalid`），一加 6T、6 写 `max_timeout = 32`、`reboot = "30s"`。重启是 SoC 的硬复位（pm8941-pwrkey 在固件拉低 PS_HOLD 之前把 PMIC 的 PS_HOLD 复位设成硬复位），设着的看门狗不会带进下一次启动。运行时也用它（`runtime`，systemd 的 `RuntimeWatchdogSec`，2026-11-30）：PID 1 每半个超时喂一次，内核不再调度（死锁、关着中断的死循环、panic 以后停住）时整机复位，不用等人硬重启。一加 6T、6 写 `runtime = "30s"`（照安卓的 watchdogd：每 10 秒喂、余量 20 秒）：醒着时 PID 1 每 15 秒（有预超时以后 10 秒，下一条）醒一次写一下，等的是普通的超时，不是闹钟，不叫醒睡着的手机；驱动在挂起时停下看门狗、醒来再开（`qcom_wdt_suspend`、`qcom_wdt_resume`，late 的系统睡眠回调，s2idle 也走），睡着的手机不会被它复位。QEMU 开机自测的机器有 i6300esb，写 `runtime = "2min"`（它的驱动挂起时不停，模拟器的睡眠是模拟的，不真挂起）。**未上真机**（[39](39-oneplus-6t.md) §14.10）。
- **看门狗的预超时**（一加 6T、6，2026-12-04，**未上真机**，[39](39-oneplus-6t.md) §14.52 第 5 步）：看门狗的复位本身什么也不留下，下一次启动只知道是它复位的（`bootstatus`），不知道当时 CPU 在做什么。骁龙 845 的 APSS 看门狗在复位（bite）之前还有一个中断（bark：`sdm845.dtsi` 里的 GIC SPI 0；`qcom_wdt` 拿到它就报 `WDIOF_PRETIMEOUT`，`/proc/interrupts` 里叫 `wdt_bark`），比复位早 `pretimeout`；内核的预超时 governor 是 panic（`phone-pstore.cfg` 的 `CONFIG_WATCHDOG_PRETIMEOUT_GOV`、`_GOV_PANIC`、`_DEFAULT_GOV_PANIC`，Nura 的配置原来没有；2026-12-04 拿 `sdm845-7.1-rc1-r0` 的树合并 Nura 的配置和全部片段，三个都是 `y`），在这个中断里 panic（`Kernel panic - not syncing: watchdog pretimeout event`），ramoops 存下记录，5 秒后内核自己重启（`CONFIG_PANIC_TIMEOUT=5`）。一加 6T、6 写 `pretimeout = "10s"`（systemd 的 `RuntimeWatchdogPreSec`）：PID 1 20 秒没喂就 panic、约 25 秒重启，比 30 秒的复位早，所以复位是 panic 的重启（高通的固件把看门狗的复位当崩溃处理时可能进崩溃转储模式，[39](39-oneplus-6t.md) §14.52）；systemd 259 喂的间隔是（超时 − 预超时）的一半，醒着时 PID 1 每 10 秒醒一次（原来 15 秒）。systemd 只在内核有 governor 时设预超时（没有时日志是 `Watchdog: no pretimeout governor detected`），驱动不支持时只记一行 `Watchdog does not support pretimeouts.`；QEMU 的 i6300esb 没有这个中断、板子也不写，不变。phone-lastboot 把这个 panic 算「看门狗复位」，留下中断打断的那段调用栈（[17](17-app-sandbox.md) §5.2）。bark 中断到不到得了 Linux（TrustZone 会不会留给自己）**未核实**。PMIC 的开机、复位原因（分开看门狗、长按、断电）Linux 下仍然读不到（`sdm845-7.1-rc1-r0` 里没有读它们的驱动，[39](39-oneplus-6t.md) §14.52），要给内核打补丁。
- **内核的卡死检测**（6T，kario-bsp 的 `phone-fajita.cfg`，2026-12-01；耗电是推断，**未上真机**，[39](39-oneplus-6t.md) §14.62）：硬件看门狗只管内核完全不调度，复位以后什么也没留下；soft lockup、hard lockup 的检测先打出哪个 CPU、哪个进程卡住，panic 让 ramoops 存下（[17](17-app-sandbox.md) §5.2）。它们唯一的定时器是每个 CPU 一个 hrtimer，每 4 秒一次（`watchdog_thresh` 是 10），空闲的核也被它叫醒：醒着时 8 个核一共每秒 2 次，挂起（s2idle）时一次也不响；hard lockup 是 buddy 那种（没有 pseudo-NMI），检查就在这个定时器里，没有 perf 事件、没有自己的中断；hung task 的 khungtaskd 120 秒醒一次。熄屏的手机大多睡着，所以一夜多出来的只是维护唤醒那几秒里的几次。workqueue 卡住的检测（2026-12-04，kario-bsp 的补丁还没发布）只有一个全局的定时器，每 30 秒，是 deferrable 的：不叫醒空闲的核，只在本来醒着的核上跑，空闲时不耗电；它的警告由 Shell 在亮屏时读 journal 得到（至多每分钟一次 `journalctl`，熄屏时不读，[40](40-testing.md) §13.1）。
- **关机**：6T 的内核走 PSCI 的 `SYSTEM_OFF`（`sdm845.dtsi` 有 `psci` 节点，`CONFIG_ARM_PSCI_FW=y`，`pm_power_off = psci_sys_poweroff`），pm8941-pwrkey 事先把 PS_HOLD 设成关机；没有 `qcom,pshold` 节点，msm-poweroff 不用。内核要是不能关机，`reboot()` 会改成停机（CPU 停在原地），不会重启。插着充电器关机，PMIC 见到充电器又把手机开起来，引导程序在命令行里写 `androidboot.mode=charger`：这时进关机充电，不进系统（§10）。
- **是什么叫醒了手机**：`hal/pm` 读 `/sys/power/pm_wakeup_irq`，Shell 记成「sleep: woke after …（irq N）」；内核只在 `CONFIG_PM_SLEEP_DEBUG`（`PM_DEBUG` 加 `PM_SLEEP`）时有这个文件，6T 的内核原来没有，日志里总是「no wake reason」。每个 Kario 内核都加 `CONFIG_PM_DEBUG=y`（`phone-power.cfg`）。
- **电源键唤醒以后**：叫醒手机的那一下键在解冻以后才到渲染器（内核在恢复时补上中断，键已经松开时补报按下和松开），Shell 收到时屏幕是关着的，就点亮它；醒来时别的东西都不点亮屏幕（不然这一下键会把它关掉）。键先到、Shell 后听说醒了，或者反过来，结果一样（`TestPowerKeyAroundAWake`）。

## 8. 长连接的耗电（估算）

应用自己的长连接（`net.keepalive`，[21](21-push.md) §8）每发一次心跳，蜂窝射频都要从空闲升到连接态（RRC 建立），收发几百字节，然后网络还让它在连接态停一段尾巴时间（运营商设的不活动定时器）才放回空闲；挂起的手机醒来还要醒着 10 秒（`awakeAfterWake`）。一次唤醒的能量按下面算（`push.WakeCost`、`push.LTEWake`）：

E = 升连接态 0.26 s × 1.2 W + 尾巴 T × 0.5 W + 醒着 10 s × 0.1 W（比挂起多出的部分），电池标称 3.85 V。

这些都是**假设的数**，量级取自公开的 LTE 测量（较早的 LTE 手机尾巴功率在 1 W 上下，现在的基带低一些），**没在 Kario 的手机上量过**；尾巴时间各运营商不同，所以当参数，取 5、10、20 秒。一次唤醒：T = 5 秒 0.275 mAh，10 秒 0.455 mAh，20 秒 0.816 mAh。

| 心跳间隔 | 唤醒次数/天 | mAh/天（T = 5 s） | mAh/天（T = 10 s） | mAh/天（T = 20 s） | 一加 6T（3700 mAh）一天的电，T = 10 s |
|------|------:|------:|------:|------:|------:|
| 1 分钟 | 1440 | 396.1 | 655.8 | 1175.3 | 17.7% |
| 5 分钟 | 288 | 79.2 | 131.2 | 235.1 | 3.5% |
| 10 分钟 | 144 | 39.6 | 65.6 | 117.5 | 1.8% |
| 28 分钟 | 51.4 | 14.1 | 23.4 | 42.0 | 0.6% |
| 系统推送（应用没有自己的连接） | 0（另加） | 0 | 0 | 0 | 0 |

- **系统推送**：整台手机只有 pushd 的一条连接，它学到的心跳最长 28 分钟（[21](21-push.md) §2），也就是上表 28 分钟那一行：每天约 51 次唤醒、23.4 mAh（T = 10 s），**所有**应用一起分摊；应用接入推送不多一次唤醒，只有真正来消息时才多（数据推送每个应用每小时最多 20 次，§3）。
- **合并唤醒**：一个应用自己的心跳若和推送心跳各醒各的，一天的唤醒是两者相加：1 分钟、5 分钟、10 分钟、28 分钟的心跳加上 28 分钟的推送心跳是 1491、339、195、103 次；Kario 让心跳搭推送心跳（半个间隔以后的任何一次唤醒都能搭），系统为它单独醒时 pushd 的心跳也搭这一次（`radio_active`，[21](21-push.md) §4.3，挂起的时间也算进 pushd 的限次），合起来是 1440、288、144、51 次，也就是两者里更频繁的那个（`push.Beat`，单元测试 `TestBatchedHeartbeats` 模拟一天）。心跳间隔不比推送心跳短的应用不多花电。
- **维护唤醒不算窗口**（`shell/sleep.go`）：挂起的手机最迟 15 分钟由 RTC 叫醒一次（§3），叫醒的只是 CPU。基带自己管 RRC 状态，应用处理器醒来不往空口发东西，射频照旧空闲，直到有东西要发（上行）或网络寻呼它（下行）。所以这样一次唤醒只花上面公式里「醒着」那一项（1 J，约 0.07 mAh）；心跳搭它，就得为心跳把射频升上来（升连接态加尾巴 5.3 J，约 0.38 mAh，T = 10 s），比心跳到期时自己醒一次只省那 0.07 mAh，心跳却提前了，以后的也跟着提前。按半个间隔开窗、15 分钟一次维护唤醒，28 分钟的心跳（pushd 的或应用的）就成了每 15 分钟一次：一天 96 次射频唤醒、43.7 mAh；不搭是 51 次射频唤醒加 51 次只醒 CPU 的维护唤醒，23.4 + 3.7 = 27.1 mAh。提前一个间隔的 f 去搭，只有 f 小于「醒着」占一次唤醒的比例才划算（T = 10 s 约 16%，5 s 约 26%，20 s 约 9%）；维护唤醒总在上一次唤醒 15 分钟后，离 28 分钟心跳的期限还有约 13 分钟（f 约 46%），中间没有别的唤醒就碰不到划算的时候。所以心跳只搭带了射频的唤醒：推送连接上的一行、一条推送、一批后台任务、某条连接来了数据、系统为某个心跳单独醒的那次；维护唤醒、闹钟、按键、充电器把手机叫醒都不算。基带为来电、短信叫醒时射频是醒着的，但 Shell 从唤醒本身分不出是谁叫醒的，也不算（等调制解调器报告射频状态，[21](21-push.md) §7）。以前 Shell 每次醒来都告诉 pushd 射频醒着（`radio_active`），只是被 pushd 按单调时钟算的限次挡掉了大半；限次改用算上挂起时间的时钟后，它会在每次维护唤醒都把射频叫起来，所以去掉了（单元测试 `TestMaintenanceWakeIsNoRadioWindow`，旧代码失败）。
- **每个应用的上限**：系统单为一个应用醒每小时最多 6 次，所以一个应用自己的心跳一天最多多出 144 次唤醒、约 65.6 mAh（T = 10 s）；要求 1 分钟心跳的应用，没有别的唤醒时心跳就晚了（它的服务器或 NAT 会断开它，它该改用更长的间隔或系统推送）。数据把冻结的应用唤醒另算，每小时最多 20 次，和数据推送一样。
- **看得见**：设置 › 电池的「自己的连接」一节按应用列出最近一天系统为它醒了几次、几次心跳搭了别的唤醒、因数据唤醒几次，和按上面 T = 10 s 估的电量（系统单为它醒和因数据醒的次数 × 0.455 mAh；搭车的不算）。这些次数（每小时的预算就是从里面算的）存在状态目录的 `shell/keepalive.json`：Shell 原地重启或崩溃后重启，接着数，不重算、不丢，重启后应用要是重新连了，也还是同一个应用的一行（[21](21-push.md) §8.2；单元测试 `TestKeepaliveSurvivesHandoff`、`TestKeepaliveLostAcrossRestart`，旧代码失败）。原地重启这条路也有自测用例「应用自己的长连接，Shell 重启后」（[40](40-testing.md) §2）：测试服务器在 Shell 的进程外，重启前冻结的应用因数据被唤醒 1 次，重启后应用进程不变、新的 Shell 接管系统那份连接，冻结后服务器再发来的消息照样唤醒它，次数接着数成 2 次，过了期限系统为它的心跳单独唤醒 1 次，服务器从头到尾只有这一条连接（没有重连）；开发机、QEMU ✓（2026-11-27），**未上真机**。崩溃后的重启（systemd 的 fd store）还是只有单元测试 `TestKeepaliveFDStore`。
- **fd 存储的预算**：为了熬过 Shell 崩溃，自己的连接在 systemd 的 fd 存储里留一份（[21](21-push.md) §8.2），和每个运行中应用的协议连接共用这个存储。存储有 512 个位置（`phone-display.service` 的 `FileDescriptorStoreMax=`，以前是 64；满了以后 systemd 只记一行日志，悄悄关掉多出来的，发的人不知道）。Shell 按 systemd 给的 `$FDSTORE` 算位置，systemd 254 以前不给，就按 64 算。分法：应用的协议连接总有位置；自己的连接每个应用最多一条，一共最多占四分之一（512 里 128 个），只用协议连接剩下的位置，它的应用的协议连接不在存储里时它也不进。放不下时，最久没用过的那条自己的连接让出位置（用过：连上、冻结时来了数据、应用在屏幕上打开过；在前台的应用算现在），从不挤掉协议连接，有了空位再放回去。它让出和拿回位置时，Shell 各记一行日志，不是每次都记。这时 Shell 崩溃，重启后的 Shell 给这个应用发 `keepalive` 事件 `lost`，文字是 `full`（`ui.KeepaliveLostFull`），应用重连，日志一行。别的原因：套接字没跟过来是 `dropped`，跟过来了但没有存下的心跳安排是 `unsaved`。为什么是 512：每个运行中的应用最多两个位置，没有手机同时跑 256 个应用（内存紧时后台应用先被结束）；一个位置 systemd 只花几百字节，512 也在服务能开的 1024 个文件以内（单元测试 `TestKeepaliveFDStoreBudget`，旧代码失败；**未上真机**）。
- **上一次推送心跳的时间**：自己连接的心跳搭不搭推送心跳，要看 pushd 上一次心跳的时间（`lastPush`），它和上面的次数存在同一个文件里。每次推送心跳都写，忙的推送连接上就是每次心跳一次闪存写入；所以只在它比存下的值晚了 10 秒（`push.KeepaliveSlack`）以上时才写，最多 10 秒写一次；没有自己的连接时不写，也不读。崩溃后恢复的就是那次推送的时间，最多早不到 10 秒。推送心跳预计能搭上一条心跳时，系统为这条心跳单独醒，最早也在预计的推送心跳 10 秒以后，所以早不到 10 秒的估计下真的推送心跳仍先到，心跳照样搭它，不多一次唤醒；最坏一次心跳晚到 10 秒，这本来就允许（`push.Beat.OwnWake`；单元测试 `TestKeepaliveLastPushAfterACrash`，旧代码失败）。

## 9. 没做的

- 长连接的功耗（§8）是估算：真机上量一次唤醒（升连接态、尾巴、醒着）的电流，换掉假设的数；射频真的醒着时（调制解调器报告），也让心跳搭它（[21](21-push.md) §7）。推送连接两端的 TCP keep-alive 2026-11-28 关了（[21](21-push.md) §4.3，**未上真机**），§8 的假定这才成立。
- 真机上的功耗测量：息屏电流、待机一天掉多少电（要板子）。量的工具有了（§5.1 的电量日志，§5.2 的待机报告），6T 上一夜还没量过（[39](39-oneplus-6t.md) §14.19）；6T 待机耗电的排查、和 postmarketOS 的比较、要内核和固件做的事在 [39](39-oneplus-6t.md) §16.16。
- 按键和动画时提频（§3 表，[37](37-motion.md) §5 第 13 条）在 6T 上没比过：开着、关着（`PHONE_BOOST_MIN=0`）和别的下限各费多少电（按频率的时间）、按键快多少，40% 和 200 ms 合不合适（[39](39-oneplus-6t.md) §14.47，**未上真机**）；带它的内核选项还没构建过。打开应用时到第一页之前也提频（冷启动，最多 1.5 s）做了，6T 上开着、关着没比过（[39](39-oneplus-6t.md) §14.56，**未上真机**）；电量日志 2026-11-30 起记按频率的时间（§5.1，**未上真机**），开着、关着提频比的时候可以读它的表（[39](39-oneplus-6t.md) §14.57）。
- 翻盖合着盖待机 7 天（[24](24-sku-framework.md) §9.10.10 的预算，**估计**）要 §3 改的两处，Shell 里做了（§3 表后，单元测试 ✓，旧代码失败）：外屏的分钟唤醒改完时间马上再睡；合着盖时维护唤醒搭推送的心跳。**未上真机**：还没有翻盖机。在真机上起作用前还缺画外屏（§9.10.11，**未实现**）；渲染器报盖子 2026-11-27 做了（[24](24-sku-framework.md) §9.10.8，**未上真机**）。要在真机上看：RTC 的分钟唤醒都响在那一分钟开始后 1 秒内（日志里 `short wakes` 一小时约 60 次，外屏的时间整分钟变）；一次分钟唤醒 SoC 醒多久（预算按 0.2–0.3 秒算）；来电、短信正赶上分钟唤醒前那 1 秒时是不是马上响（Shell 只按时间把这 1 秒里的唤醒当成 RTC 的，要靠内核的唤醒事件拦住挂起，直到 telephonyd 拿到它）；合着盖一夜只剩心跳那一种周期唤醒（`suspend_stats` 和日志）。
- 真机上的挂起：基带（来电、短信）和按键是不是板子的唤醒源、深睡时通知灯还闪不闪（PMIC 的灯自己闪就闪，内核的定时器触发器随 CPU 停下），6T 上见到的只有电源键叫醒（[39](39-oneplus-6t.md) §16.9）和基带的通道取消挂起（§3 表后）。6T 的唤醒源是读内核源码列的、一夜掉多少电、睡着时来电和短信几秒响、电源键到亮屏几秒，都没量过（[39](39-oneplus-6t.md) §14.19，**未上真机**）。熄屏半小时挂起睡成几次、被取消几次，基带安静和 Wi-Fi 开关各差多少，睡着时 Wi-Fi 连着（WoWLAN）在 6T 上好不好用、一小时被 Wi-Fi 叫醒几次、睡得比路由器的租期久时租约续没续上，也没量过（[39](39-oneplus-6t.md) §14.28，**未上真机**）。
- 熄屏时谁叫醒 CPU（§3）只在开发机上量过：6T 上每个进程、每个中断醒多少，开发机上没有的 ModemManager、iwd、journald、内核线程各占多少，待机后的第一声（按键音、铃声）晚多少，都**未上真机**（[39](39-oneplus-6t.md) §14.58）；QEMU 上也没量。还没改的：telephonyd 接 ModemManager 时每秒醒一次泵 sd-bus（`MmModem::tick`，可以改成照 `sd_bus_get_timeout` 等事件）；Shell 每次例行检查读 4 遍 `/sys/class/power_supply`；nfcd 每分钟的闲置检查和 smsd 每分钟的 `sweep` 可以只在有事时设定时器；一次例行检查的活分到 Go 的十几个线程上。
- 6T 上插上充电器能不能把手机从挂起里叫醒、叫醒后多快亮屏（§1「插上电源」），**未上真机**；按住电源键多少秒复位（§7），只有用户估的约 12 秒（报告 007），没量过。
- 接近传感器（通话时贴脸息屏）**未实现**（[11](11-platform-architecture.md)）。
- 只读 RTC 的偏移和开机设时钟（§6）**未上真机**：RTC 关机、重启时是不是一直在走，偏移存得对不对，不联网重启后时间对不对，都要在 6T 上看。
- 关机充电（§10）6T 上进得去、按住电源键开得了机（报告 009，第一次按住没开，§10「按住电源键开机」），低电量不让开机、熄屏挂起、充电电流都没在 6T 上看过（QEMU 上 ✓，熄屏挂起 QEMU 上没有）。
- 只有电源键和音量键时（没有触屏、也没接键盘的板子；6T 有触屏，报告 007–009），除了电源菜单和快速选卡（§7），别的系统界面都答不了，**未实现**：来电（电源键、音量键只让它静音，接不了也挂不了）、闹钟（短按电源键能稍后提醒了（§7），停止还要触屏或键盘）、紧急警报和闪信、SIM 卡 PIN 码、锁屏 PIN 码（设了 PIN 就解不了锁）、防盗锁、USB 信任电脑和蓝牙配对的确认、应用无响应的对话框。按键约定（像闹钟响时短按电源键算稍后提醒那样）可以补上。
## 10. 关机充电（充电器把关着的手机开起来）

> 状态：开发机上单元测试 ✓、生成器的测试 ✓，QEMU 上 ✓（`make yocto-charger-test`，2026-11-26：生成器选了充电目标、充电画面、系统没起、5 秒熄屏、电源键亮屏、拔掉模拟的充电器 3 秒后关机）；低电量不让开机、到电量自己开机、「已充满」和充电电流：开发机上单元测试 ✓（假的 sysfs），QEMU 上 ✓（同一个检查的两次启动，见下面「测试」）；熄屏挂起：开发机上单元测试 ✓（假的 sysfs 和假的挂起），QEMU 照 Shell 不挂起 ✓，真的挂起**未上真机**；按住电源键时一按下就亮屏、显示进度、从内核记的按下算 2 秒（报告 009，2026-11-28）：开发机上单元测试 ✓（Go 和 Rust），QEMU 上渲染器报按下 ✓（`hold-down`，两次启动，2026-11-29），其余 QEMU 上**未验证**。6T 上：插着线从电源菜单关机进了充电画面，按住电源键开了机（报告 009，第一次按住没开，改法是上面这一条）；别的都**未上真机**（6T 上要查的见 [39](39-oneplus-6t.md) §14.10「关机充电」）。

**为什么**：关着的手机插上充电器，PMIC 把它开起来（插上充电器是一个开机原因），由引导程序决定起什么。一加 6T 的 ABL 设着 `off-mode-charge:1`、`charger-screen-enabled:1`，这时在命令行里加 `androidboot.mode=charger`（实测，[39](39-oneplus-6t.md) §16.9；正常开机是 `androidboot.mode=normal`），Android 照它只起充电画面。Kario 以前不看这个参数，插着线关机、关着插线，起来的都是整个系统：用户看到的是「关机以后又开机」。

**怎么认出来**：`phone-charger-generator`（systemd 的生成器，`/usr/lib/systemd/system-generators/`，phone-fw 装）。开机时 systemd 在加载任何单元以前跑它，它读 `/proc/cmdline`，里面有 `androidboot.mode=charger` 就在生成器的早期目录里把 `default.target` 指向 `phone-charger.target`，把 `bluetooth.target` 指向 `/dev/null`，往内核日志写一行 `phone-charger-generator: androidboot.mode=charger: booting phone-charger.target`。它前后还有别的 `androidboot.mode=` 也一样算：报告 008 里充电器开的那次开机，6T 的 ABL 先写了 `androidboot.mode=charger`、后面又写了 `androidboot.mode=normal`，生成器以前取最后一个，起来的就是整个系统（2026-11-27 改；报告 009 上插着线关机进了充电画面）。命令行里的 `systemd.unit=` 仍然优先（systemd 自己的规矩：生成器只改 `default.target`，有 `systemd.unit=` 时 systemd 不看它；开发者要进别的目标时）。不放在 initramfs 里：initramfs（`slot-init`）只负责找到根、挂上，QEMU 和 A/B 布局各自不同；起哪个目标是 systemd 的事，生成器在每种布局、每块板子上都一样，也能在开发机上直接测（`SYSTEMD_PROC_CMDLINE` 代替 `/proc/cmdline`，和 systemd 自己的生成器一样）。

**从电源菜单关机**（报告 008，2026-11-27；报告 009 上 ✓：插着线点「关机」、再确认，进了充电画面）：插着线在电源菜单里点了「关机」，上一次启动的 journal 里走的却是 `systemd-reboot.service`，起来的是整个系统；再关一次才真的关机，充电器又把它开起来，这次命令行里两个 `androidboot.mode=`，照上面的老规矩又进了整个系统。查过：「关机」那一项只调 `systemctl poweroff`，镜像里没有把关机改成重启的东西（logind 的 drop-in 不管电源菜单，没有 `systemd-poweroff` 的 drop-in，`phone-charger` 只在关机充电时按住电源键才重启，那次没在关机充电里）；Shell 记的 `power: poweroff` 或 `power: reboot` 只在 `/run/phone/shell.log`，关机就没了，所以报告里看不出选的是哪一项。最像的原因（推断，**未验证**）：没接键盘的 6T 用手指点菜单，一行约 5 mm 高，「重启」紧挨在「关机」下面，点一下就选中，手指落得低一点就是「重启」；触摸屏的坐标准不准报告里还等用户确认。改了三处：点屏幕选「关机」「重启」要在对话框里再确认一次（§7「电源菜单」）；这一行现在进 journal，下次看得出选了什么、怎么选的；真关机以后充电器开机时 ABL 写两个 `androidboot.mode=`，生成器认 `charger`（上面），进关机充电。

**起什么**：`phone-charger.target` 只要 basic.target（udev、journald、挂载、电源和输入的驱动）加三个服务，不要 multi-user.target，所以 Shell、telephonyd、ModemManager、iwd、应用、推送都不起：

| 单元 | 做什么 |
|------|--------|
| `phone-charger.service` | `/usr/bin/phone-charger`（kario-system 里的 `programs/chargercmd`），挂了 2 秒后重起 |
| `phone-charger-radios.service` | 在 udev 的冷插以前把 `/usr/lib/phone/charger-modprobe.d/` 的黑名单拷进 `/run/modprobe.d/`：6T 上是 `phone-qcom-charger` 装的 `qcom_q6v5_mss`（基带的远程处理器，驱动一加载就启动基带）和 `ath10k_snoc`（WCN3990 的 Wi-Fi）。目录空着（QEMU）就不跑 |
| `phone-charger-test.service` | 只在命令行有 `phone.charger-test=1` 或 `=start` 时跑（QEMU 的检查） |

蓝牙：控制器的设备要 `bluetooth.target`，它被屏蔽了，bluetoothd 不起；`phone-qcom-btaddr` 也不跑（`ConditionKernelCommandLine=!androidboot.mode=charger`）。GPS 在基带里，跟着基带不起。所以没有一个无线电开着。

**屏幕和按键**（`programs/chargercmd`）：

- 画面用面板上的同一个渲染器（phone-paint，协议 `phone.frame/1`，[23](23-renderer-protocol.md)）：一帧待机界面，`status.charging` 让它画状态栏的闪电和日期下面充电的大电池和百分比（§1、[37](37-motion.md) §3），下面一行写电池在做什么：「正在充电，47%」「正在快速充电，47%」、电池自己说充满（`status` 是 `Full`）时「已充满」（100% 但电池还说 `Charging` 时照旧是「正在充电，100%」：电量计还在补最后一点）、「正在充电，2%，电量过低，无法开机」（下一条）、「未检测到电池」「充电器已拔出，即将关机」；读不出电量（没有 `capacity`）时不写百分比。电池报 `current_now` 时第二行是充电电流，如「1520 mA」：只写大小，不写正负（sysfs 的规定是充进电池为正，旧驱动和 `test_power` 反过来，6T 的 bq27411 是哪种**未上真机**），每秒随电源重读，亮着时跟着变；拔了线不写。提示「长按电源键开机」。语言、时区、12/24 小时制、主题、亮度照 Shell 存着的设置（`shell.LoadStandby`，和 Shell 的待机界面一样）。
- 亮 5 秒熄屏；电源键一按下就亮屏，松开后再亮 5 秒，亮着时点一下（不到 0.5 秒就松开）熄屏。面板、背光照 Shell 的规矩（§7）：熄屏先关背光再关面板，亮屏等渲染器回答面板开了再开背光，一次只要一个开关。
- **按住电源键开机**（报告 009，2026-11-28，**未上真机**）：电源键一按下就亮屏（黑着也一样，不等松开），提示改成「继续按住，即可开机」，提示上方一根进度条，从按下算起 2 秒填满；到 2 秒（`keys` 消息的 `power_long`，渲染器在键还按着时报长按）提示「正在开机…」，`systemctl reboot`，引导程序这次见到的开机原因是重启，起来的是整个系统。没到 2 秒就松开：不开机，提示回到「长按电源键开机」，屏幕从松开起再亮 5 秒（这一下点亮了屏幕，或者按了 0.5 秒以上）；屏幕本来亮着、点一下就松开的照旧熄屏。重启失败就留在充电画面，再按住再试。
  - **为什么**：报告 009 里黑屏时第一次长按不开机、屏幕一直黑，第二次才开。熄屏 5 秒以后手机挂起；叫醒它的那一下键解冻以后才到渲染器（§7「电源键唤醒以后」），渲染器以前从读到按下才开始数 2 秒，屏幕要等松开或长按才亮。用户按着看不到反应，不到「恢复的时间加 2 秒」就松了手，算成短按；手机这时醒着，第二次按住才数满（推断，那次的 journal 没取到，**未验证**）。现在充电程序在 `keys` 里要 `power_down`：渲染器一读到按下就报（带内核记的按下到读到过了多少毫秒），按住的时间从内核记的按下算（事件的 `CLOCK_MONOTONIC` 时间戳，[23](23-renderer-protocol.md) §3.1），恢复用掉的时间算在按住里；充电程序收到按下就亮屏、画进度。Shell 不要它，Shell 的电源键不变。不认它的旧渲染器不报按下，充电程序照旧只等松开或长按。这样改了以后还剩充电程序起来后的第一下键（d107 的 QEMU 充电测试第二次启动查到的，2026-11-28）：phone-paint 的读键线程开始等键时取 `keys` 的设置，充电程序的 `keys` 常在它已经等着时才到，这一下就照旧不报按下、从读到算 2 秒，而插着线关机后第一次按住正是这一下；现在读到事件以后才取设置（`kms.rs` 的 `key_loop`），QEMU 上 ✓（两次启动的 `hold-down`，2026-11-29），**未上真机**。
  - **为什么还是 2 秒**：和安卓的充电画面一样：AOSP healthd 充电模式的 `POWER_ON_KEY_TIME` 是 2 秒，从按下算，按下时就亮屏，没到时间松开不开机；用安卓手机的人按住开机就是这个手感。比电源菜单的 600 ms 长：起整个系统比开菜单重，包里压一下、看一眼电量的短按都远到不了；又远短于 PMIC 的强制复位（§7「按住电源键不放会重启」）。关着的 6T 按住多久开机（PMIC 的开机去抖加上 ABL）**没量过**，[39](39-oneplus-6t.md) §14.10 里量；量出来和 2 秒差得多再定。现在的 2 秒从按下算、包括恢复的时间，比以前「读到以后再 2 秒」短。
  - 进度每 100 ms 走一格（20 格），帧里 `idle.progress` 是 0 到 1（[23](23-renderer-protocol.md) §4），phone-paint 画在提示上方；不认它的渲染器只写那句提示。按住时屏幕不会到时间熄灭（按下时亮 5 秒，2 秒就到）；渲染器一直没说这一下怎么结束（键盘设备没了），到时间熄屏时就忘了它。电量太低时照样显示进度，到 2 秒是「电量到 3% 时开机」（下一条）。
- **面板开了却没起来**（2026-11-28，**未上真机**）：渲染器开面板的回答带 `warn`（phone-paint：面板开了以后 0.5 秒里没完成一次翻页，命令模式的 DSI 面板挂起以后没起来就是这样，§7「屏幕的开关一次一个」），充电程序和 Shell 一样把面板关掉、250 ms 后再开一次（只一次，背光等第二次开好再亮，日志 `panel: on, but …; turning it off and on again`）。以前充电程序不看 `warn`，照样开背光，挂起以后面板没起来就一直黑着。它是不是报告 009 黑屏的原因之一**不知道**。
- **电量太低不开机**（`bootMinLevel`）：电量低于 3%，或者电量计自己说快没电（`capacity_level` 是 `Critical`，bq27411 的 SOCF 标志，默认约 2%），按住电源键不重启：屏幕亮起，那一行写「正在充电，2%，电量过低，无法开机」，提示改成「电量到 3% 时开机」，接着充；电量到了 3% 自己重启进系统（用户已经按住要开机了，不用再按一次）。等着时拔掉充电器照样 3 秒后关机。没有电池的板子（接着电源的开发板）从不挡；有电池却读不出电量的，只看 `Critical`，不因为读成 0 就一直不让开。为什么是 3%：电量计的 0% 已经是它在负载下的截止电压（bq27411 的 Terminate Voltage），不用再另看电压；整个系统开机（基带启动、面板、所有服务）要的电流比电脑的 USB 口给的多，差的由电池出，0–2% 的电池在开机路上就会掉到截止电压关机，PMIC 见到充电器又开进关机充电，一次次循环；3% 是 6T 的 3700 mAh 里约 110 mAh，远多于开机那几十秒用的（推断），而电量计在 0% 附近的误差也有一两个百分点（所以不用 1%）。Android 的充电程序（AOSP healthd 的充电模式）同样在电量低于机型设的门槛（`ro.charger.boot_min_cap`）时不理按住电源键，Kario 用一个数，不按板子设；6T 上开机时的电流和电压降**未上真机**，量过以后再定要不要按板子写。
- **熄屏时挂起**（`programs/chargercmd/sleep.go`，用 Shell 的 `hal/pm` 和同一个判断 `shell.OpenSleep`）：板子能挂起（主板配置的 `suspend`、内核有 `mem` 或 `freeze`、有 RTC 唤醒闹钟、有能叫醒的键）时，屏幕熄了、面板关好了（渲染器回答过、背光已关）、离上一次按键和熄屏都过了 5 秒、离上一次醒来过了 6 秒、没有正在拔线关机、充电器不在认的途中（`usb_type` 答 `EAGAIN`）、没有别人拿着唤醒锁，就挂起；RTC 每 10 分钟叫醒一次重读电量（充满了、拔了线而充电器的中断没叫醒手机，最迟 10 分钟也知道），等着电量开机时每分钟一次。电源键、充电器的插拔叫醒它：起来时把每个能叫醒手机的充电器设备的 `power/wakeup` 打开（6T 的 PMI8998 充电器的插线中断 `usb-plugin`，已经开着就不动），日志写明哪些（`sleep: mem 5s after the screen goes off; woken by the power key, the RTC every 10m0s and the chargers …`）；power_supply 的每次变化都是一个唤醒事件，所以判断要睡和真的睡之间来的插拔会让内核取消这次挂起（`wakeup_count` 的握手，§3）。醒来 6 秒内不再睡：叫醒它的那一下键、插拔的 uevent 在解冻以后才到；bq27xxx 的驱动读属性时用 5 秒内（按内核的节拍，挂起时节拍停着）读过的数。叫醒它的是电源键时，那一下一读到按下就点亮屏幕，按住照样开机（上面「按住电源键开机」）。QEMU（主板配置没有 `suspend`）走 Shell 的同一条路，不挂起，日志 `sleep: off (the board cannot be woken from suspend)`。挂起失败（不是被唤醒事件取消）就不再挂起，日志写明。状态文件写着 `sleep`（`mem`、`freeze` 或 `off: …`）、`sleeps`（睡了几次）、`awake`（现在为什么醒着）。
- 拔掉充电器：屏幕亮起写「充电器已拔出，即将关机」，3 秒内没插回去就 `systemctl poweroff`（线松了一下不算）。起来时就没有充电器（开机途中拔了）也一样。没有电池的板子（接着电源的开发板）从不因为拔线关机。
- 电源每变一次（power_supply 的 uevent）马上重读；收不到 uevent 时每秒读一次；能挂起的板子醒着时也每秒读一次（醒着的时间很短）。
- 日志进 journal（`journalctl -b -u phone-charger`）：每次按下电源键一行（`power key: down`；恢复以后才读到的带 `(… ms before the renderer read it)`），每次短按、长按一行（`power key: pressed (185 ms)`、`power key: held (2000 ms)`），拔插、电量太低不开机（`battery at 2%: too low to start; starting at 3%`）、到了电量开机（`battery at 3%: starting`）、重启或关机一行，挂起和醒来各一行（`sleep: mem until …`、`sleep: woke after … (irq …)`）；当前的状态在 `/run/phone/charger`（一行 JSON：屏幕、面板、有没有电池、电量、充没充、电池自己的 `status`、`current_ua`（报了才有）、那一行字、`too_low`、`pending`（按住过、在等电量）、`holding`（电源键正按着、画着进度）、正在重启还是关机、`sleep`、`sleeps`、`awake`），USB 控制台上看得到（bring-up 镜像的 `phone-bringup-usb` 在 sysinit.target 里，照样起）。
- **测试**：`programs/chargercmd` 的状态机测试每条规则一个（低电量等电量开机、`Critical`、读不出电量、没有电池、等着时拔线、挂起的时机、「已充满」、电流），`sleep_test.go` 用假的挂起测握手（数过以后来的键赢）、面板没关好和唤醒锁时不睡、被取消和挂不起来；`main_test.go` 在假的 sysfs（6T 的 bq27411 和 PMI8998、RTC、`/sys/power`、能叫醒的键）上跑整个程序：2% 时按住等、到 3% 开机，「已充满」和电流，主板配置有 `suspend` 时熄屏 5 秒后往 `/sys/power/state` 写 `mem`、充电器的 `power/wakeup` 被打开，没有时照 Shell 不睡。拿掉这次的改动这些都失败。按住开机（报告 009）：`TestPressOnTheDarkScreenShowsTheHoldAndStarts`（黑屏时按下就亮、恢复后 700 ms 才读到的按下一亮就是 35%、按满开机）、`TestTapWithTheKeyDown`（短按）、`TestHoldLetGoEarly`（没到时间松开）、`TestHoldNeverEndedAndTooLow`，`main_test.go` 的 `TestRunStartsTheSystemOnAHold`（假的渲染器像 phone-paint 那样报按下）和 `TestRunTurnsAWarnedPanelOffAndOn`（面板带 `warn` 时关了再开，第二次在 250 ms 以后）；phone-paint 的 `a_press_read_late_is_held_from_the_kernels_key_down`（按住从内核记的按下算，Shell 的照旧）、`the_idle_progress_fills_a_bar_over_the_hint`；拿掉改动（按下不亮屏、按住从读到时算、不看 `warn`）都失败。`make yocto-charger-test` 起两次：第一次在原来的检查以后看 QEMU 不挂起（`sleep` 是 `off: …`）、`test_power` 设成 `full` 和 1500000 µA 时画面写「已充满」和电流、电量设成 2% 时那一行和按住电源键（模拟的电源按钮按住 2.4 秒）以后不重启，再拔线关机；第二次（`phone.charger-test=start`，QEMU 带 `-no-reboot`）2% 时按住、改成 3%，手机自己重启。两次按住以后都查充电程序的 journal 有 `power key: down`（`hold-down`，渲染器报了按下，2026-11-28 加，QEMU 上 ✓，2026-11-29 连跑三次）。它请主机按电源键的请求和自测的一样是控制台文件的行，没按就每 10 秒再说一遍（[40](40-testing.md) §2），这样改了以后 QEMU 上**未验证**。

**另一个办法：`fastboot oem off-mode-charge 0`**，不采用。照 AOSP 对 fastboot 的规定（[Off-mode charging](https://source.android.com/docs/core/architecture/bootloader/fastbootd#off-mode_charging)），关掉以后引导程序跳过充电模式，「像用户按了电源键一样」开机：开机是 PMIC 见到充电器做的，ABL 只决定起什么，关掉它手机照样开，只是起来的是整个系统、命令行里也不再有 `androidboot.mode=charger`，Kario 连认都认不出来。2026-11-23 Nura 上「关机 2 秒后又开机」就是这样子。另外它是每台手机各自在 fastboot 里敲的一步，换手机、刷回 OxygenOS 再刷回来都可能丢，6T 的 ABL 认不认这条命令也没试过（`oem help` 是 `unknown command`，[39](39-oneplus-6t.md) §16.3）。关机充电不用动引导程序的设置，关着充电时屏幕上看得到电量，拔线就关。

**没做的**：

- 电量的大电池仍画在待机界面的位置上，只是那几行字变了，没有专门的充电画面设计（充电动画、按电量变色的大电池）。
- 电量太低时不让开机的门槛是一个数（3%），不按板子设；6T 上开机要多少电**未上真机**。
- 挂起只在 6T 这样的板子上有，**未上真机**：充电器的插拔能不能把手机从挂起里叫醒、醒来多快、bq27411 醒来以后的电量是不是新的、`current_now` 的正负，都要在 6T 上看。
- 只有 6T 的引导程序这样说；别的板子的引导程序（骁龙模块板、QEMU）不写 `androidboot.mode`，生成器什么都不做。

## 11. 省电模式

> 状态：2026-11-30，开发机上单元测试 ✓（Shell、设置、phone-paint），自测「省电模式」见 §5；同一天起自动系统更新、照片网格预取的缩略图也等着它，商店的更新检查本来就是等着它的后台任务（单元测试 ✓，自测「系统更新：省电模式开着时自动更新不检查、不下载」）；2026-12-01 起接着电源时状态栏也标着它（下面「状态栏」一行；单元测试和 phone-paint 的像素快照 ✓，GPU 合成的路径在开发机的 llvmpipe 上 ✓）；2026-12-04 起接着带不动手机的电源（电脑的 USB 口）、电池放电满一分钟时照样起作用（单元测试和自测 ✓）；**未上真机**：6T 上省下多少电没有量过，状态栏的标在 6T 上没再看过，6T 接着电脑时 bq27411 报不报 `Discharging` 也没看过（[39](39-oneplus-6t.md) §14.49）。

像安卓的「省电模式」、iOS 的「低电量模式」：用户在设置 › 电池里打开，或者没接电源时电量降到设定的百分比自己打开（`shell/saver.go`）。

**什么时候开、关**：

| 情况 | 省电模式 |
|------|----------|
| 设置 › 电池 › 省电模式 | 用户打开、关掉（`settings.set` 的 `battery_saver`，1 开、0 关） |
| 没接电源，电量降到设定值（默认 15%，可选 5%、10%、15%、20%、30%、从不，`battery_saver_at`，0 是从不） | 自己打开，提示「省电模式已开启：电量 15%」；每次放电只自己开一次：在这个电量以下被用户关掉，电量再低也不再自己打开，充过电才会（这个状态存在设置里，Shell 重启也记得） |
| 接着电源 | 开关不变，但不起作用（状态栏照样标着它，设置里写「已开启，接着电源时暂停」）；拔掉电源又起作用 |
| 接着电源，电池却在放电（`Power.Draining`：电脑的 USB 口给的比手机用的少，§1） | 每次例行检查都在放电、满一分钟后照样起作用（设置里写「已开启：减少动画……」，日志 `battery saver: in force (external power, but the battery discharging at 230 mA)`，电量计给电流时写上多少 mA）；又充满一分钟才再暂停：亮屏时放电、息屏一会儿又充上，不来回切；插上头几秒驱动还没认出充电器、一阵忙时的放电，都不到一分钟。拔掉线就不再记着，再插上充电器马上暂停。这时它也算没充电：电量降到设定值时自己打开，在设定值以下关掉的不再自己打开。同一条规则也管要充电的事（2026-12-04 加）：要求充电的后台任务（商店的自动更新检查，和每个登记时带 `charging` 的任务，[22](22-developer-api.md) §4.7）在这样的电源上等着、不为它们唤醒，正跑着的被停掉（`job.stop`，原因 `unplugged`），日志 `job … waits: the power source is too weak to charge the phone`；今晚安装的系统更新也不装，装到一半的停下，早上告诉用户电源太弱（[25](25-system-update.md) §6），照安卓 JobScheduler 看电池是否真在充电的做法。状态栏的闪电、「充电时屏幕常亮」、设置首页的「· 充电中」还是跟着线插没插 |
| 充电时电量从 90% 以下升到 90% | 自己关掉（像安卓 10 起的做法；iOS 是 80%）。接着电源、电量已经在 90% 以上时用户打开的，不会马上关 |

开发机的模拟电池（82%）不让它自己打开；自测的 `power` 设的电量照真的算。

**起作用时做什么**：用户的设置一样也不改，每一处在用设置时问一句「省电模式在不在起作用」，所以关掉（或接上电源）时一切马上照旧，Shell 重启了也一样：

| 方面 | 做法 |
|------|------|
| 动画 | 设置 › 动画效果是「标准」时按「减弱」（[37](37-motion.md) §5 第 7 条）；设成「关」的照旧关。以前电量低于 15% 没充电时自动减弱，现在由省电模式做 |
| 刷新率 | 最高 60 Hz（`ui.StandardHz`，phone-displayd 的 `cap:battery`，[08](08-display-adaptive-refresh.md) §5）；以前也是电量低于 15% 时封顶 |
| 后台任务 | 应用不在前台时它的任务（`job.schedule`，[22](22-developer-api.md)）和 Shell 的通讯录同步都等着：到期不跑，也不为它们叫醒手机（睡眠的决定不看它们的截止时间）；省电模式一结束，下一次例行检查就把到期的一批跑掉。前台应用的任务照跑；家长远程管理的检查照跑（孩子不能靠打开省电模式躲开家长的规则） |
| 应用商店的更新检查 | 商店的更新检查和下架清单是它的两个后台任务（[07](07-ecosystem-and-store.md) §4.1），上一条就让它们等着：取下架清单（连同商店目录，每 6 小时）在商店不在前台时不跑；查更新、自动更新的任务只在接着电源时跑，那时省电模式本来就不起作用。打开商店照常刷新，用户点的下载照常下 |
| 自动系统更新 | 不检查也不下载（[25](25-system-update.md) §6 的条件多了一条，日志 `automatic update: not now: battery saver`），一小时后再看也一样；正在后台装的当场停下、暂停（增量包停在检查点，整包断开下载），设置里写「省电模式开着，自动更新已暂停；关掉省电模式或充电时继续」。省电模式一结束（关掉或接上电源），下一次例行检查（1 秒内）就再看条件、检查或接着装，不等平时的一小时（暂停的是一分钟）。用户在设置里点的安装照常装完 |
| 照片的缩略图 | 照片网格（图片应用、系统照片选择器）只做屏上显示的那些格子，焦点前方预取的 4 行（[19](19-core-apps.md) §2.1）不做：焦点移到新的一行时，那一行的缩略图晚一帧出现。打开网格、看大图照常。省电模式一结束，下一帧又预取 |
| 应用自己的长连接 | 系统为一个应用的心跳单独叫醒手机，等到它间隔的 2 倍才醒，每小时最多 3 次（平时 6 次）；它的心跳照旧搭别的唤醒（推送心跳、推送、任务、数据），从半个间隔起就搭。间隔比服务器要的长，服务器可能断开它，应用醒来时重连。前台应用的心跳照它自己的间隔 |
| 系统推送的心跳 | 不改：pushd 学到的已经是网络留得住连接的最长间隔（最长 28 分钟，[21](21-push.md) §2），再长连接会被运营商的 NAT 断掉，重连（TCP 加 TLS 握手）比心跳费电，推送也会丢 |
| 位置 | 不在前台的应用拿不到位置：`location.get`、`location.watch` 回 `location is for the foreground app only while battery saver is on`（`ui.ErrLocationSaver`；没被允许「始终」的应用照旧回 `ErrLocationBackground`），正在看位置的后台应用停下，不再因为看位置而不冻结；省电模式一结束，因此被冻结的应用被叫醒，接着看。前台应用照常；家长远程管理问位置照常 |
| 息屏 | 最多 15 秒不按键就息屏（设置的更短就照设置；模拟器慢渲染器的 `PHONE_SCREEN_OFF` 更长时照它）；最后 5 秒照旧先调暗 |
| 状态栏 | phone-paint 把电池画成警示色（电量低时也是，像 iOS 的黄色电池），文本渲染器在电池左边写 🍃（帧里状态栏的 `saver`，[23](23-renderer-protocol.md)）；不认它的渲染器照常画电池。这一条跟着开关走：接着电源、省电模式在等着时也标（像 iOS 充电时的黄色电池），关掉（或充到 90% 自己关）才不标。2026-12-01 以前只在起作用时标，6T 接着电脑的 USB 线时（调试一直接着）开着也看不出来（测试报告 016 §2.7） |

**设置**（`apps/settings/battery.go`）：电池页「省电模式」一节：开关（写着它现在在做什么：「已开启：减少动画、降低刷新率、暂缓后台任务和后台定位，15 秒后息屏」，或「已开启，接着电源时暂停」），下面是自己打开的电量（「电量 15% 时自动开启」……「从不自动开启」），再下面一行说明（「……电池在充电时暂停，充电到 90% 时自动关闭……」；2026-12-04 以前写「接着电源时暂停」）。设置首页电池那一行起作用时写「12% · 省电模式」；显示与亮度 › 刷新率的封顶写「省电模式：现在最高 60 Hz」。`settings.get` 的 `saver`：`{on, in_force, at, at_choices, off_at, timeout}`（[22](22-developer-api.md) §4.5）。

**日志**：`battery saver: on (the user)`、`battery saver: on by itself (battery at 15%, set to turn on at 15%)`、`battery saver: off (charged to 90%)`、`battery saver: in force`、`battery saver: in force (external power, but the battery discharging at 230 mA)`（接着带不动的电源时；电量计不给电流时没有 ` at … mA`）、`battery saver: not in force (external power)`（或 `(off)`）；任务等着时一行 `job sync of com.example.mail waits: battery saver`；自动系统更新 `automatic update: not now: battery saver`，装到一半时 `automatic update: stopping: battery saver`、`automatic update: paused (battery saver)`。

**测试**：Shell 的 `TestBatterySaverManual`（每一处跟着它；接着电源不起作用；充到 90% 自己关；用户的设置没被改；日志）、`TestBatterySaverTurnsOnByItself`（16% 不开、15% 开并提示；关掉后 14% 不再开，重读设置后 13% 也不开；充过电再开；7%、10.5% 设不进；从不；设成 30% 马上开）、`TestBatterySaverDefersJobs`（后台应用的任务和通讯录同步不跑、不叫醒手机，前台应用的任务和家长检查照跑，结束后跑掉；拿掉睡眠决定里的那一句，测试失败：截止时间早过了，手机说「马上有事」一直不睡）、`TestBatterySaverKeepalive`（10 分钟的心跳 20 分钟才单独醒，每小时 3 次，前台的照旧）、`TestBatterySaverLocation`（后台拿不到、原因是省电模式，没被允许「始终」的原因照旧，冻结的应用在结束时被叫醒、接着看；拿掉叫醒那一句，测试失败）；原来的 `TestMotionSetting`、`TestDisplaySettingAndBattery` 改成经省电模式；设置的 `TestBatterySaverRows`；phone-paint 的 `the_battery_saver_colours_the_battery`。旧代码上都失败（没有这些设置和字段）。后来加的：`TestBatterySaverHoldsAutoUpdate`（服务器有新版本，省电模式开着时不检查、不下载，一小时后也不；关掉或接上电源后下一次例行检查就装好）、`TestBatterySaverPausesAutoInstall`（装到一半打开省电模式：停在检查点、暂停、设置里写原因，一分钟后再看还暂停着，关掉后下一次例行检查就从检查点接着装好）、`TestBatterySaverLetsTheUserInstall`（用户点的安装不停）、`TestBatterySaverHoldsThumbnailsAhead`（照片网格只做显示的 15 格，不做前方的 12 格；结束后做）、`TestBatterySaverHoldsTheStore`（商店不在前台时下架清单不跑、不叫醒手机，在前台时跑，接上电源后更新检查跑）。前两个和缩略图的那个在改之前的代码上失败；拿掉省电模式结束时的那一句（`saverChanged` 里让自动更新马上再看），前两个也失败（要等一小时、一分钟）。用户安装和商店的两个改之前就通过：商店的任务本来就等着，这里没改代码，只是钉住。状态栏的标（2026-12-01）：`TestBatterySaverManual` 里接着电源时两种状态栏都还标着、充到 90% 自己关以后都不标；`TestBatterySaverMarkOnPhonePaint`（phone-paint 像这里构建的那样无头画，经帧和补丁：开着时状态栏的电池变成警示色、别处一个像素不变，拔着和接着电源都一样）；这两个在改之前的代码上失败（接着电源时没有标）。phone-paint 的 `the_gpu_composes_the_battery_saver_as_the_cpu_path`（6T 用的 GPU 合成：开着、关着、接着电源，合成出来的画面和 CPU 画的逐字节相同，开关只重画状态栏）改之前就通过：标不是在 GPU 上丢的，只是钉住。带不动的电源（2026-12-04）：`TestBatterySaverWeakSource`（接着电源、电池放电 59 秒还暂停，满一分钟起作用、每一处跟着、日志；充电不到一分钟不暂停，满一分钟暂停；拔掉再插上充电器马上暂停；关着时在这样的电源上降到 15% 满一分钟自己打开，关掉后 14% 不再开），在改之前的代码上失败（一分钟后还暂停着：`saverOn`、动画、息屏、`settings.get` 都不跟着）；`hal/power` 的 `TestAWeakSourceDrains`（充电器 `online`、电池 `Discharging` 才算；电池在充、`Not charging`、`Full`，拔掉的，没有充电器报 `online` 的都不算）。要充电的事（2026-12-04）：`TestChargingJobsWaitOnAWeakSource`（电池在电源上放电满一分钟后，到期的 `charging` 任务不跑、写明为什么等、不为它唤醒；充上电满一分钟后跑；跑着时电源变弱被停掉，原因 `unplugged`，停下后不在这电源上重跑），`TestNightInstallConditions` 和 `TestNightInstallStops` 的「weak source」（这样的电源上今晚不装，装到一半的停下，判为没装、设置里写电源太弱，下一晚接着装），在改之前的代码上都失败（任务照跑、照装）。自测见 §5。

**没做的**：

- 6T 上省下多少电（同一段使用，开和不开时电量日志里的平均电流，§5.1）、60 Hz 的封顶在 6T 上不起作用（它的面板只有 60 Hz），都**未上真机**（[39](39-oneplus-6t.md) §14.49）。
- 视频的封面帧和尺寸（`probeVideos`，Shell 起来时和视频进图片时问 mediad，[19](19-core-apps.md) §2.1）不等省电模式：开机时 Shell 还没读设置，别的时候是用户刚把视频加进图片（经确认、或电脑经 MTP 拷进来，连着电脑时接着电源）。没有封面帧，网格里那一格是空的。
- 省电模式不降 CPU 的频率（安卓有的机型会），按键时的提频（§3）照旧；它不动键盘背光、亮度（屏幕最费电，只是更早熄灭）、Wi-Fi 和蓝牙的扫描，**未实现**。
- 自己打开时只有一个提示：屏幕熄着时来的提示看不到，靠状态栏的电池颜色和设置里的那一行。安卓发一条通知、带「关闭」，Kario 没做（一条通知会让通知灯闪、屏幕亮，反而费电）。
- 手机正在睡时降到设定值，要等下一次醒来（任务、推送心跳、维护唤醒，一般最迟 15 分钟）才打开。
- 带不动的电源只有省电模式这样看：只在接着电源时跑的后台任务（商店的更新检查）、今晚安装的系统更新、「充电时屏幕常亮」仍然把任何外接电源都算充电；设置首页电池那一行接着这样的电源时写「· 充电中」；**未实现**。一分钟、不看放电多大（推断 bq27411 把很小的电流当 0，满电接着充电器时不报 `Discharging`）都是推断，6T 接着电脑时亮屏、息屏各报什么**未上真机**（[39](39-oneplus-6t.md) §14.49 第 6 步）。

## 12. 发热降速

> 状态：2026-11-30，开发机上单元测试 ✓（Shell、phone-paint），自测「发热降速」用模拟的温控区（[13](13-prototype.md)）；2026-12-01 起坏读数里加上 tsens 的错误码、一次跳 20 度以上的读数要下一次读数印证才算、温时也像省电模式那样让自动系统更新和预取的缩略图等着（单元测试 ✓）；2026-12-04 起读不出来的那一次也停在上一次算数的读数上，第 3 次才不算这个温控区（单元测试 ✓），热时 GPU 路径上的渲染器也回到 CPU（单元测试 ✓）；**未上真机**：6T 上有哪些温控区、读到多少度、这些阈值合不合适、传感器会不会读错，都没在真机上看过（[39](39-oneplus-6t.md) §14.61）。

手机热了先慢下来、暗一点，实在太热就带着提示干净地关机（`shell/thermal.go`）。

**读什么**：Shell 每 5 秒随例行检查读一次内核的温控区 `/sys/class/thermal/thermal_zone*/`（`type` 和 `temp`，千分之一度），在主循环外读（电池的温控区要经 I2C 去读电量计，[39](39-oneplus-6t.md) §16.11 见过一次 sysfs 的读不返回）。按类型分成几类，每类有自己的三档上限（度）：

| 类 | 温控区的类型 | 温 | 热 | 危急 |
|----|--------------|----|----|------|
| CPU | `cpu*`、`cluster*`（sdm845：`cpu0-thermal`…`cpu7-thermal`、`cluster0-thermal`、`cluster1-thermal`） | 80 | 90 | 105 |
| GPU | `gpu*`（`gpu-top-thermal`、`gpu-bottom-thermal`） | 80 | 90 | 105 |
| 电池 | 名字里有 `batt`，或以 `bq27`、`bms` 开头（6T：电量计 bq27411 的 `bq27411-0`） | 42 | 47 | 60 |
| 外壳 | 名字里有 `skin`（6T 没有） | 40 | 44 | 55 |

别的温控区（基带、内存、Wi-Fi、相机、PMIC 的）只归内核管。手机的档是所有温控区里最高的那一档：一个温控区到了上限马上升档（可以一下跳到危急），要降到它越过的那个上限以下 3 度才降一档（回差）。CPU、GPU 的上限在内核的被动触发点（GPU 85 度、CPU 的 LMh 95 度，见下）前后，危急在内核的临界点（110 度）之前；电池的危急在锂电池放电的上限 60 度；外壳的「热」是手握着觉得烫的 44 度。

**不算数的读数**（`thermalCounted`）：这个温控区停在它上一次算数的读数上，档不变；开机以来还没有算数的读数时它不算档，所以一个从开机就读错的传感器不会让手机关机。内核自己的临界点照常在下面。不算数的有三种：

- 坏读数（`thermalFault`，日志每个温控区记一次）：不可能是温度的（低于 -40 度或高于 150 度：电量计没校准、单位不对、内核的无效值 -274 度），和 tsens 读寄存器失败时当温度交上来的错误码。读 6T 内核的驱动（2026-12-01）：tsens v2（sdm845）的温度是 12 位带符号的十分之一度；`get_temp_tsens_valid` 把 `tsens_hw_to_mC` 读寄存器失败时返回的负错误码当温度、返回成功，`temp` 就读到 -1…-4095（千分之一度，比如 -EINVAL 是 -22，即 -0.022 度）。tsens 和电量计的温控区只读得出整十分之一度，所以这个范围里不是整十分之一度的是错误码，-0.1 度这样的照常是温度。电量计 bq27411（驱动 bq27xxx）：温度寄存器是十分之一开尔文，驱动减 2731，power_supply 再乘 100；I2C 出错时驱动返回错误码，`temp` 读不出来（下面的「读不出来」）；寄存器读成 0x0000、0xFFFF 是 -273.1、6280.4 度，在范围外。这两个驱动在 -40…150 度之间没有别的错误值。
- 跳变：和这个温控区上一次算数的读数差 20 度以上（`thermalJumpC`；两次读隔 5 秒，电池不会变得这么快），先不算，日志记一行；下一次读数也在 20 度以外、同一边（还那么高，或还那么低）才算，回来了就当那一次读错了，中间夹一个坏读数也不算印证。真的变这么快的（突然满载的 CPU）晚一次读、约 5 秒才算；降温也一样，危急时一次低的读数不会取消关机。模拟的温控区（自测）设多少算多少。
- 读不出来：`temp` 读失败（电量计的 I2C 出错时 bq27xxx 返回错误码；读 6T 内核的驱动，它每次都经 I2C 现读温度寄存器）。和坏读数一样停在上一次算数的读数上：危急时读不出来一次，关机的 10 秒不重新算、横幅不收；到时那一次读不出来也照样关机（上一次算数的还是危急）。日志里 `watching` 那一行也不因此再记（原来读不出来时这个温控区不在，记一次，下一次读出来又记一次）。自上一次算数的读数起第 3 次读不出来（`thermalFails`，约 15 秒）就不再算这个温控区，日志记一行，档按其余的温控区（危急时就不关机了）；之后要等一次算数的读数才再算它：跳变照样要下一次印证，等着的时候也不再停在旧的读数上。

**各档做什么**（不改用户的设置，每一处问一句「热不热」，凉下来马上照旧）：

| 档 | 做法 |
|----|------|
| 温 | 按键、触摸、动画时不再提 CPU 的下限（§3 的提频，`shell/boost.go`），正提着的也放下；省电模式让等着的（§11），温时也等着：不在前台的应用的任务和通讯录同步不跑（日志 `job sync of com.example.mail waits: the phone is warm`），家长检查、前台应用的任务照跑；自动系统更新不检查、不下载（`automatic update: not now: the phone is warm`），正在后台装的停在检查点、暂停，设置里写「手机发热，自动更新已暂停；凉下来后继续」（`shell/updateauto.go`）；照片网格不预取焦点前方的缩略图，只做显示的（`shell/thumbs.go`）。凉下来马上跑掉等着的任务，下一次例行检查就再看自动更新的条件（和省电模式结束时一样，不等一小时），下一帧又预取。用户自己点的安装、选了「今晚」的安装照常（省电模式也不管它们）。睡眠的决定照旧为任务的截止时间叫醒手机：到那时多半已经凉了 |
| 热 | 温的那些，加上：渲染器每秒最多 30 帧（phone-paint 的 `fps`，[23](23-renderer-protocol.md)：动效每一步隔 33 毫秒，面板的模式不变）；刷新率最高 60 Hz（phone-displayd 的 `cap:heat`，[08](08-display-adaptive-refresh.md) §5）；背光暗 20%（不低于最低亮度）；在 GPU 路径上画的渲染器重起在 CPU 上，降到温再回去（`shell/gpuguard.go` 的 `gpuHeat`，[42](42-gpu-rendering.md) §11.3；日志 `renderer: the phone is hot; starting it again on the CPU (thermal level hot: gpu-top-thermal)`）；提示一次「手机发热，正在降速降温」 |
| 危急 | 亮屏，横幅「手机过热 · 正在关机降温」；10 秒后的那次读（最晚约 15 秒）还是危急就 `systemctl poweroff`，凉到危急以下 3 度就不关、横幅收起。模拟的温控区（自测）从不关机 |

**和内核的分工**：内核自己的温控照常在下面跑，Shell 不写冷却设备，也不改充电电流。6T 的内核（sdm845-mainline 的 `sdm845-7.1-rc1-r0`，Nura 的配置，2026-11-30 读的设备树和配置）：

- 编进去的：默认调速器 `step_wise`（也有 `power_allocator`），`CONFIG_QCOM_TSENS`（两个 tsens，21 个温控区）、`CONFIG_QCOM_LMH`、`CONFIG_QCOM_SPMI_TEMP_ALARM`、`CONFIG_CPU_THERMAL`、`CONFIG_DEVFREQ_THERMAL`、`CONFIG_THERMAL_EMULATION`（每个温控区有 `emul_temp`，root 写进去就假装是那个温度，6T 上的步骤用它）。
- CPU：`cpu0-thermal`…`cpu7-thermal` 有 90、95 度的被动触发点，但没有冷却映射，step_wise 不管它们；真正降频的是 LMh，在硬件里：65 度起盯着，95 度起降频，94.5 度放开，经 `qcom-cpufreq-hw` 的中断告诉调度器。110 度是临界点。
- GPU：`gpu-top-thermal`、`gpu-bottom-thermal` 85 度的被动点映射到 GPU 的 devfreq（step_wise 一级级降频），90 度 hot，110 度临界。
- 其余：`aoss0`、`aoss1`、`q6-modem`、`mem`、`wlan`、`q6-hvx`、`camera`、`video`、`modem` 只有 90 度的 hot 点（驱动没挂 hot 的处理，内核到了只发事件）；`cluster0`、`cluster1` 110 度临界；PMIC 的 `pm8998-thermal` 105 度被动、125 度临界。
- 临界点：内核记一行 `critical temperature reached`，经 `hw_protection` 有序关机（跑用户态的 poweroff）；`CONFIG_THERMAL_EMERGENCY_POWEROFF_DELAY_MS=0`，没有强制关机的兜底。Shell 的危急档在它之前，带提示。
- 电池：电量计 bq27411 的驱动报 `temp`，power_supply 为它注册一个没有触发点的温控区，类型是它的名字 `bq27411-0`，Shell 读的就是它。它不报 `health`（2026-12-04 读的驱动：bq27411 用 `bq27421_props`，里面没有 `POWER_SUPPLY_PROP_HEALTH`，sysfs 就没有这个文件）；电量计自己的过温标志（Flags 寄存器的 OT 位，驱动按 `BQ27XXX_O_UTOT` 读进缓存）只经 `health` 报成 `Overheat`，所以用户态看不到。

**高温充电**归充电器，Kario 不重复做：6T 的充电器是 PMI8998 的 SMB2（驱动 `qcom_smbx`）。读这个内核的驱动：它把快充电流固定写成 1.95 A，注释说按温度调电流要等「温度监控接上以后」，现在没接；它只把充电器硬件的电池温度状态（JEITA 的软上限、硬上限）报成充电器的 `health`（`Warm`、`Cool`、`Overheat`、`Cold`）。高温时降电流、停充是 PMI8998 硬件按自己的 JEITA 设置做的，阈值是引导程序或芯片默认留下的，驱动不设；PMI8998 自己的电量计在 6T 的设备树里是关的，硬件 JEITA 读的热敏电阻接没接在电池上也没查到。它在 6T 上实际怎样，**未上真机**（[39](39-oneplus-6t.md) §14.61 第 5 步）。

**日志**：`thermal: watching cpu0-thermal (cpu), …, bq27411-0 (battery)`（没有时 `thermal: no zone of a kind the Shell watches under /sys/class/thermal; the kernel's trips alone`）；`thermal: hot (was warm): gpu-top-thermal (gpu) at 91.0 C, limits 80/90/105`；`thermal: normal (was warm): every zone under its limits`；`thermal: cooled under critical; not powering off`；`thermal: critical for 10s (…): powering off`；坏读数 `thermal: bq27411-0 (battery) reads 6553.5 C, not a temperature: not counted`（每个温控区一次）；跳变 `thermal: bq27411-0 (battery) went from 30.0 to 61.0 C in one read: counted once the next read agrees`；读不出来第 3 次 `thermal: bq27411-0 (battery) did not read 3 times: left out until a read counts`。转储的 `thermal`（`phone-shell --dump`，`/run/phone/shell-dump.json`）：档、每个温控区算数的温度和档（这次的读数不算数时多一个 `read`，是读到的数；自上一次算数起读不出来过时多一个 `failed`，是几次）、告诉渲染器的帧数上限、是不是模拟的。

**测试**：Shell 的 `TestZoneLevel`（升档、回差、一下跳到危急、逐级降）、`TestThermalKind`（6T 的温控区和电量计）、`TestReadZones`（读不出来的温控区也在，标着读失败）、`TestThermalReadsOffTheLoop`（主循环外读、5 秒一次、换了温控区以前开始的读不算）、`TestThermalWarmStopsTheBoost`、`TestThermalWarmHoldsJobs`（拿掉 `boost.go`、`jobs.go` 里的那一句，这两个失败）、`TestThermalHot`（渲染器收到 `fps` 30、新起的渲染器也收到，`cap:heat`，背光暗 20%，提示一次，回差以内不变，降到温全部恢复）、`TestThermalCritical`（横幅；凉下来不关；模拟的不关；真的关：开发机上 Shell 只说它会关）、`TestThermalFaultIsNoLevel`（坏读数不算档、只记一次、旁边好的温控区照算；原来电池卡在 6553.5 度就危急、10 秒后关机；255 度也在里面，范围那一半 2026-12-01 以前就有，所以它在那时的代码上已经通过）、`TestThermalTsensErrnoIsAFault`（tsens 交上来的 -EIO、-EINVAL、-ETIMEDOUT 是坏读数：热着的核还是热，只记一次，转储里有 `read`；-0.1 度照常算；原来那个核读成 0 度上下、降回正常，下一次读又提示一次）、`TestThermalJumpWaitsForTheNextRead`（电池从 30 度一次跳到 61 度：不亮屏、不准备关机，回到 31 就算了；55、61 连着两次才危急；危急时一次 30 度还是危急，再一次才降；中间夹一个坏读数不算印证；20 度以内马上算；模拟的设多少算多少；原来一次 61 度就危急、亮屏说要关机）、`TestThermalWarmHoldsAutoUpdate`、`TestThermalWarmPausesAutoInstall`（温时自动更新不检查、不下载，装到一半的停下、暂停、设置里写原因，凉下来下一次例行检查就装好；原来照常检查、下载、装）、`TestThermalWarmHoldsThumbnailsAhead`（温时照片网格只做显示的 15 格，不做前方的 12 格，凉下来做；原来照常预取）。最后五个在改之前的代码上失败；拿掉 `thermalLevel` 里凉下来时让自动更新马上再看的那一句，两个更新的测试也失败（要等一小时、一分钟）。`TestThermalCritical` 多读一次（真的温控区从 30 跳到 61 要下一次印证）。2026-12-04 加的 `TestThermalFailedReadKeepsTheCountdown`（经 sysfs 那样的文件读：危急时电量计读不出来一次，关机的时间和横幅不变，日志不再记 `watching`；到时那一次读不出来也关机；原来那一次这个温控区不在、降回正常，下一次读又从头算 10 秒）和 `TestThermalFailedReadsLeaveTheZoneOut`（自上一次算数起第 3 次读不出来就不算这个温控区，只记一次，危急时就不关机了；不算它的时候跳变不停在旧的读数上，中间夹一次读不出来不算印证；从来没读出来的不算档；转储里有 `failed`）在那以前的代码上都失败。模拟的温控区总读得出来，所以读不出来没有自测。`TestShellsHeatMovesTheRendererOffTheGPU`（2026-12-04：热时 GPU 路径上的渲染器重起在 CPU 上，降到温回去；改之前的代码上渲染器不退出，失败）、`TestThermalLogsTheZones`、`TestThermalFPSStep`（自测的 `thermal fps`：声明了 `fps` 的渲染器查告诉它的，文本渲染器查 Shell 给它的上限）；phone-paint 的 `a_cap_slows_the_steps_not_the_panel`、`the_shells_cap_spaces_the_steps`（30 帧时转场每一步隔 25 毫秒以上，放开后回到 17 毫秒；不处理 `fps` 时失败）。自测「发热降速」用 `thermal <类型> <度>` 模拟温控区（`shell/thermal_headless.go`）。

**没做的**：

- 阈值按 sdm845 的触发点和锂电池的常识定，没在 6T 上量过外壳温度和这些温控区的关系；6T 没有外壳温控区，**未验证**。
- 挂起时不读，也不为它叫醒：睡着的手机不怎么发热，内核的 tsens 中断和临界点照常。
- 读错的传感器：一直读错、又在范围里的（比如电量计一直报 61 度），只看数分不出来，照样算，**未实现**。电量计自己的过温标志（bq27411 的 OT）没拿来互相印证（比如电池危急、没有这个标志时多等一次读数）：6T 和 6 的内核里 bq27411 不报 `health`（见上「和内核的分工」），Shell 读不到这个标志；要先在 kario-bsp 的内核里给 `bq27421_props` 加上 `POWER_SUPPLY_PROP_HEALTH`（也可以送上游），再做 Shell 这边，**未实现**；负责人定了（2026-12-04）不做：不改内核，也不互相印证。6T 上的传感器会不会读错、电量计的读会不会失败**未上真机**（[39](39-oneplus-6t.md) §14.61 第 6、7 步）。
- 温的时候不停正在跑的任务（它们的唤醒本来就短）；不限后台应用的 CPU、不降应用自己的帧率（只降渲染器的）；热时不暂停相机、录像，**未实现**。
- 状态栏没有发热的标记；危急的横幅不能取消（有意如此）。
- 主板配置（SKU）里不能改温控区的分类和阈值，**未实现**。phone-displayd 自己的 `--thermal-zones`（`cap:thermal`，[08](08-display-adaptive-refresh.md)）和这个是两回事；有了 Shell 的档，板子不必再配它：热时离开 GPU 路径也跟着 Shell 的档（2026-12-04 起，[42](42-gpu-rendering.md) §11.3），所以 6T 的 displayd 单元不写温区。

## 13. 待机：每台手机的耗电预算和默认的待机策略（设计，2026-12-05，**未实现**）

> 状态：设计和数字，全是**估计**（厂商的数据手册、发表的测量和 §8 的模型），没有一项在真机上量过；策略本身**未实现**，实现拆成了 §13.5 的任务。机主（2026-12-04）：待机是这台手机最大的长处；6T 上待机一天掉约 20%；直板 T9 和直板全键盘要**轻度使用一周**，翻盖**三天**；省电模式（§11）的一部分变成默认的待机；手机按装着的应用在网络上真正要什么调整耗电（鸿雁，以后像微信那样挂着长连接的应用）。

### 13.1 每台手机的预算

共同的前提（**估计**）：电池标称 3.85 V；留 10% 给老化、低温和电量计的误差（同 [24](24-sku-framework.md) §9.10.10）。「轻度使用」一天按：亮屏共 30 分钟（看时间、看消息、回几条，约 40 次），约 200 mA（QCM6490 醒着，加 2.8–3 英寸 IPS 屏和背光中等亮度，150–250 mA），100 mAh；通话 10 分钟（VoLTE，贴耳灭屏），约 250 mA，42 mAh；收 30 条短信或推送，每条一次射频唤醒 0.455 mAh（§8 的模型，T = 10 秒），14 mAh；一天共约 **155 mAh**。能用的天数 = 0.9 × 容量 ÷（24 × 待机的平均电流 + 155）。

直板 T9 和直板全键盘（Quectel SG560D-EM，4 GB，LTE 寻呼周期 1.28 秒（PF=128），Wi-Fi 关，没有外屏）的待机，按部件：

| 部件 | 待机时的状态 | 电池端平均（mA） | 每天（mAh） | 依据 |
|------|------|-----:|-----:|------|
| 模组睡着：SoC 挂起（AOSD、CXSD）、PMIC、基带 DRX 寻呼、4 GB 内存自刷新 | s2idle | 5.80 | 139.2 | Quectel SG560D 硬件设计手册 V2.0 §6.3，LTE-FDD PF=128（[24](24-sku-framework.md) §9.10.10） |
| 推送心跳 | 学到 28 分钟，LTE，一天 51 次，每次 0.455 mAh | 0.98 | 23.4 | §8 |
| 维护唤醒 | 今天：最多 15 分钟一次，只醒 CPU，一天 96 次，每次约 1 J；深度待机里搭心跳的唤醒 | 0.30（深度待机 0） | 7.3（0） | §8 |
| 基带叫醒主机 | 电话和短信，一天约 20 次，每次醒 10 秒 | 0.06 | 1.4 | [24](24-sku-framework.md) §9.10.10 |
| 作业、闹钟和别的唤醒 | 一天约 10 次，每次约 1 J | 0.03 | 0.7 | **估计** |
| 传感器和小芯片 | VCNL4040 关断、BMA400 睡着、TCA8418 空闲 | 0.01 | 0.2 | [24](24-sku-framework.md) §9.10.10 |
| Wi-Fi | 关；连着、省电模式时多 0.5–1.5 mA | 0 | 0（连着 12–36） | [24](24-sku-framework.md) §9.10.10 |
| 应用自己的长连接 | 搭推送心跳时 0；一个 10 分钟的心跳自己叫醒手机多 2.73 mA | 0 | 0（+65.6） | §8 |
| 合计，今天的策略 | 维护唤醒不合并，Wi-Fi 关，没有自己的长连接 | 7.18 | 172.3 | |
| 合计，深度待机（§13.3） | 维护唤醒搭心跳 | 6.88 | 165.1 | |

每台手机（**估计**）：

| 手机 | 电池 | 只待机 | 轻度使用 | 到目标要什么 |
|------|------|------|------|------|
| 直板 T9 | 1500–2000 mAh（[24](24-sku-framework.md) §9.6 的物料单） | 2000 mAh：10.9 天（今天的策略 10.4 天）；1500 mAh：8.2 天 | 2000 mAh：5.6 天（今天的策略 5.5 天）；1800 mAh：5.1 天；1500 mAh：4.2 天 | 一周轻度使用要约 **2500 mAh**（7 ×（165.1 + 155）÷ 0.9）；2000 mAh 一周只够每天约 92 mAh 的使用：亮屏约 20 分钟、通话 5 分钟、10 条消息 |
| 直板全键盘 | 同上；机身宽约 66 mm，放得下更大的电池 | 同上 | 2500 mAh（约 5 × 50 × 66 mm，按翻盖电池的能量密度**估计**）：7.0 天 | 2500 mAh 刚好一周 |
| 翻盖 | 1800 mAh（[24](24-sku-framework.md) §9.10.7） | 合盖 7.3 mA（[24](24-sku-framework.md) §9.10.10：外屏每分钟唤醒，维护唤醒搭心跳）：9.2 天 | 4.9 天 | 三天轻度使用要约 1100 mAh，1800 mAh 有余：三天里每天可用约 365 mAh，亮屏约 75 分钟、通话 20 分钟 |
| OnePlus 6T（试机，不是产品） | 标称 3700 mAh，电量计的满电 2735 mAh（报告 009） | 机主说的约 20%/天：平均 22.8 mA（按 2735；按 3700 是 30.8 mA） | 3.1 天（6.4 英寸 AMOLED 亮屏按约 350 mA、通话 300 mA，一天约 239 mAh）；内核的深睡补丁加上 Kario 这边干净（[39](39-oneplus-6t.md) §16.16 的 15–20 mA）：3.7 天 | 一周轻度使用要待机 4.7 mA，低于 6T 上的 Android（10–25 mA）：6T 的硬件做不到；6T 是量这个策略的地方（挂起的时间占比、每小时的唤醒、睡着的电流），不是目标 |

由此（**估计**）：

- 模组睡着的 5.8 mA 占了直板一周预算（2000 mAh：10.7 mA）的一半多。剩下的里面最大的是推送心跳（0.98 mA），其次是今天每 15 分钟的维护唤醒（0.30 mA）。所以软件要做到：只有一个周期唤醒（心跳），别的都搭它；应用的长连接也搭它（一个自己醒的 10 分钟心跳 2.73 mA，是一周预算的四分之一）；灭屏待机时挂起的时间占比在 99% 以上（醒着灭屏比睡着多约 26 mA（§8 的模型；6T 上 postmarketOS 量到多 60–70 mA），每 1% 的时间醒着多 0.26–0.7 mA）；每多一次射频唤醒每小时，多 0.46 mA。
- 直板一周轻度使用要约 2500 mAh 的电池，或者更轻的使用（每天约 20 分钟亮屏）：物料单的 1500–2000 mAh 不够，由机主决定。翻盖的三天有余。
- 网络给的也算：寻呼周期 PF=32 多约 2.2 mA，运营商的 NAT 只撑 5 分钟时心跳多约 4.5 mA（[24](24-sku-framework.md) §9.10.10 的表），哪一个都让直板到不了一周；设置 › 电池要说出原因（§13.5 的 wt-standbybudgetcheck）。

### 13.2 今天做到哪里，差什么

| 待机要的 | 今天 | 差的 |
|------|------|------|
| 灭屏后很快挂起 | 灭屏 30 秒、没有东西让它醒着就挂起；挂起失败再试，被唤醒事件取消就退避（§3） | 无 |
| 只有一个周期唤醒 | 只有翻盖合盖时维护唤醒搭推送心跳（§3）；直板和 6T 最多 15 分钟醒一次 CPU | 直板 0.30 mA（一周预算的 3%）：深度待机里每台手机都搭心跳（§13.3） |
| 后台应用不跑 | 离开前台 10 秒冻结（cgroup freezer）；推送和作业一起唤醒、有上限（数据推送每个应用每小时 20 次，`normal` 的最多等 15 分钟，[21](21-push.md) §2） | 深度待机里 `normal` 的等到窗口 |
| 后台作业 | 最短 15 分钟一次、最多推后 30 分钟（`shell/jobs.go`）；省电模式下后台应用的作业等着，也不为它们叫醒手机（§11） | 没开省电模式时期限一到就叫醒手机：深度待机里只在窗口跑 |
| 应用自己的长连接 | 从半个间隔起搭本来就有的唤醒，为一个应用单独叫醒每小时最多 6 次；省电模式下两倍间隔、每小时 3 次（§8、§11、[21](21-push.md) §8.2） | 每个自己醒的 10 分钟心跳 2.73 mA：深度待机里只搭推送心跳和窗口，用户可以豁免（§13.3） |
| 基带灭屏少说话 | 灭屏、没有通话时 telephonyd 让 ModemManager 进 terse（§3） | 6T 上**未上真机** |
| Wi-Fi 睡着也连着 | 挂起前设 WoWLAN 的 `disconnect`（§3） | 连着要 0.5–1.5 mA；没连上时醒着的扫描（iwd 的周期扫描）深度待机里不要 |
| 醒着时少醒 | 灭屏后各进程的定时器从每秒 310 次降到 9.2 次（开发机，§3 的表） | 6T 和 QEMU 上没量 |
| 醒一下就睡 | 外屏的每分钟唤醒更新完时间马上再睡（§3） | 只带来推送心跳的唤醒仍醒 10 秒（`awakeAfterWake`）：一天 51 次约 0.15 mA |
| 省电模式（§11） | 用户开，或掉到设定的电量自己开 | 关于待机的几项（作业等着、后台不给位置、长连接心跳拉长）只在省电模式里：一部分变成深度待机的默认（§13.3） |
| 量 | 电量日志和 `phone-powerlog report`（§5.1） | 6T 上还没量过一夜（[39](39-oneplus-6t.md) §16.16 的「量到的」表是空的）；`phone-dev standby-report`（任务 wt-standbyreport）**未实现** |
| 内核睡多深 | 6T：sdm845 主线的 s2idle，`aosd`、`cxsd` 为 0，postmarketOS 量到挂起约 50 mA（[39](39-oneplus-6t.md) §16.16） | 深睡补丁不在 kario-bsp 里；参考手机的 QCM6490 在主线上睡多深**未验证** |

6T 的 20%/天（**推断**）：按电量计的 2735 mAh 是平均 22.8 mA，低于 postmarketOS 在没打补丁的 sdm845 上量的挂起 50 mA；要么 Kario 的内核（`sdm845-7.1-rc1`）在这台 6T 上睡得比那个数深，要么那 20% 是在几个小时里量的、里面有醒着的时间。一夜的报告（§13.4）会说清是哪一种。直板一周的 10.7 mA 在 6T 上无论如何到不了（§13.1 的表）。

### 13.3 默认的待机策略（像 Android 的 Doze）

Android 6 起有 Doze：灭屏、不充电、静止一段时间后进「打盹」，应用的网络、作业、同步和闹钟都推到维护窗口里，窗口之间越隔越长；Android 7 加了不要求静止的浅打盹；高优先级的 FCM 消息、电话和用户的闹钟照常叫醒。Kario 的推送本来就是系统的一条连接（[21](21-push.md)），周期唤醒只剩它的心跳，所以窗口放在心跳的唤醒上：射频反正要起来，窗口几乎不多花。

阶段：

| 阶段 | 什么时候进 | 什么时候出 | 和上一阶段不同的 |
|------|------|------|------|
| 醒着 | 亮屏；灭屏不到 30 秒；有东西让它醒着（通话、放声音、装更新、电脑在用 USB、刚为推送或作业叫醒的应用） | | 和今天一样 |
| 浅待机 | 灭屏 30 秒以上，没有东西让它醒着（今天的挂起） | 亮屏、按键 | 和今天一样：维护唤醒最多 15 分钟，作业按期限，长连接从半个间隔起搭别的唤醒、为一个应用单独叫醒每小时最多 6 次 |
| 深度待机 | 灭屏 30 分钟、不在外部电源上（§11 里太弱的电源算不在）、没有通话和声音、电脑没在用 USB；有加速度计的板子还要灭屏以来没动过（每次醒时读加速度计自己的低功耗活动标志，加速度计不当唤醒源）；没有加速度计的（6T 的传感器在 SLPI 后面，[39](39-oneplus-6t.md) §10；QEMU）灭屏 60 分钟 | 亮屏（按键、开盖、电源键）、插上外部电源、来电、用户的闹钟响；看到动过就回浅待机，再静止 30 分钟又进 | 只有一个周期唤醒：推送心跳（最多 28 分钟；没有推送连接可靠时（断了、还没听到心跳、过期了）维护唤醒照旧 15 分钟）；维护窗口放在第 1、2、4 次心跳的唤醒上（约 30 分钟、1 小时、2 小时），之后每 2 小时一个；窗口里跑后台作业、应用商店和系统更新的检查、给应用的 `normal` 数据推送、通讯录和日历同步、等着的长连接心跳；窗口之间这些都不叫醒手机 |

窗口为什么只长到 2 小时（**估计**）：窗口搭在心跳的唤醒上，射频已经起来，多花的只是做事的 CPU 时间（10–30 秒，0.07–0.2 mAh）：每次心跳都开窗口一天约 10 mAh（0.4 mA），每 2 小时一个约 2.4 mAh（0.1 mA）；再长省得不多，作业和同步却晚得多。

省电模式（§11）的哪几项在深度待机里成了默认：

| 省电模式的一项 | 深度待机里默认 | 为什么 |
|------|------|------|
| 后台作业等着 | 是：只在窗口跑（屏幕灭着，没有前台应用；家长管理的检查照旧按期限） | 作业本来就允许推后 |
| 应用商店的更新检查和下架列表 | 是：在窗口里 | 同上 |
| 自动系统更新的检查和下载 | 是：在窗口里；用户选的今晚安装照旧（[25](25-system-update.md) §6） | 同上 |
| 应用自己的长连接心跳拉长 | 换成对齐：只搭推送心跳和窗口，不为一个应用单独叫醒；豁免的应用照今天的规则 | 每个自己醒的 10 分钟心跳 2.73 mA |
| 后台不给位置 | 是：不在前台的应用拿不到位置（家长管理问手机在哪照常回答） | GNSS 开着要几十 mA |
| 动画减弱、最高 60 Hz、15 秒灭屏、不预先做缩略图 | 否：只在省电模式里 | 都是亮屏时的事 |
| Wi-Fi、蓝牙的后台扫描 | 新加（省电模式今天也没有）：深度待机里不扫；没连上的 Wi-Fi 到亮屏或窗口才扫 | 醒着扫一次要几百毫秒的射频 |

总是马上叫醒的：电话（包括应用的网络电话 `kind: "voip"`）、短信和彩信、高优先级的推送（有标题和正文的通知、`priority: "high"` 的数据，仍是每个应用每小时最多 20 次）、用户的闹钟和计时器、定时通知（`notify.schedule`）、紧急警报、家长管理的检查。

应用在网络上要什么：

- 用系统推送的应用（像鸿雁，[21](21-push.md) §8.1）什么都不用做：心跳是系统的，消息到了照常提醒；`normal` 的数据推送等到窗口。
- 声明了自己长连接的应用（`net.keepalive` 的 `every_s`，[21](21-push.md) §8.2）：深度待机里它的心跳从半个间隔起搭推送心跳或窗口出去，系统不为它单独叫醒手机，所以实际间隔是推送心跳的（最多 28 分钟）。它的服务器或运营商的 NAT 等不了这么久时连接会断，应用在下一个窗口拿到 `closed` 再连；服务器发来的数据照旧叫醒它（每小时最多 20 次）。要在深度待机里也马上收到消息，就用系统推送；做不到的（像微信那样服务器不走系统推送的），用户可以豁免它。
- 用户能豁免的（设置 › 电池 › 待机，按应用）「待机时不限制」：它的作业按期限跑，它的长连接心跳按自己的间隔（仍受每小时 6 次的上限），有「始终允许」位置权限的照旧拿位置；旁边写着按 §8 估的每天耗电。系统推送、电话和短信不能关。开发者选项里有「不进深度待机」，量的时候对比用。

### 13.4 怎么量

- 今天（017b 镜像）：一夜不插电、灭屏，早上 `phone-powerlog report -since HH:MM`（§5.1，[39](39-oneplus-6t.md) §14.19 第 2 项），记下电量的百分比，留下 `/var/lib/phone/power.jsonl*`；017b 的回复已请测试者量这一夜。
- 018 起：`phone-dev standby-report`（任务 wt-standbyreport，**未实现**）一条命令给出每小时掉的百分比和 mAh（电量计的 `charge_now`、`current_now`）、挂起的时间占比、按来源分的每小时唤醒（内核的唤醒源、Shell 的唤醒记录、推送心跳、基带和 Wi-Fi 的中断）、每个应用的网络唤醒和亮屏的分钟，并把原始文件存进报告包。
- 和预算比的数（直板一周，**估计**；6T 睡着的电流由它的硬件和内核定，比的主要是后几行）：

| 量 | 直板一周的预算 | 在报告的哪里 |
|------|------|------|
| 睡着的电流 | ≤ 6.5 mA（模组 5.8 mA 加余量）；6T：没有深睡补丁约 50 mA，有了约 25 mA | `Time` 表挂起那一行的平均 mA |
| 灭屏待机时挂起的时间占比 | ≥ 99% | `Time` 表 |
| 深度待机里每小时的唤醒 | ≤ 4（心跳 2.1、电话短信约 0.8、别的约 0.4；浅待机再加维护唤醒 4） | 唤醒源的表 |
| 每次唤醒平均醒着的秒数 | ≤ 12 秒 | 挂起之间醒着的时间 |
| 心跳之外基带每小时的唤醒 | ≤ 1 | 基带唤醒那一行 |
| 深度待机里每小时的 mAh | ≤ 7（直板） | 每小时的 mAh |

- 018 的测试步骤（写进回复 018，按 wt-standbyreport 做好的命令）：(1) 充满，睡前拔掉，记下百分比和时间，灭屏，Wi-Fi 照平时；(2) 早上 `phone-dev standby-report`（还没有它时 `phone-powerlog report -since <睡前的 HH:MM>`），存下输出；(3) 一天照平常轻度使用，记下大约亮屏多少分钟、打了几分钟电话，晚上再跑一次；(4) 另一夜关掉 Wi-Fi 再量一次；结果填进 [39](39-oneplus-6t.md) §16.16 的「量到的」表。

### 13.5 实现的任务和没做的

实现拆成 `.verify/agents/backlog.md` 第 3 层（低功耗）最前面的几项，每项约两小时，都带测试：wt-standbyphases（阶段和状态机）、wt-standbywindows（深度待机唯一的周期唤醒和维护窗口）、wt-standbykeepalive（长连接对齐心跳和按应用豁免）、wt-standbyradios（深度待机里的 Wi-Fi、蓝牙扫描和后台位置）、wt-heartbeatshortwake（只带来心跳的唤醒马上再睡）、wt-standbybudgetcheck（SKU 写电池容量和待机目标，报告和设置 › 电池拿实测比预算）、wt-standbysettings（设置 › 电池 › 待机：豁免和昨夜的结果）。

没做的：

- 数字全是**估计**：模组的睡眠电流是 Quectel 在它自己的系统上量的，主线 Linux 上**未验证**；亮屏、通话的电流和「轻度使用」的定义按同类手机估；6T 上一夜都还没量（§13.4）。
- 直板的电池：一周轻度使用要约 2500 mAh，物料单写的是 1500–2000 mAh，由机主决定。
- 判断静止要加速度计，只有参考手机有（BMA400，[24](24-sku-framework.md) §9.3）；6T 和 QEMU 按时间。
- 策略本身**未实现**（上面的任务）。
