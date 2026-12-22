# 应用层待办：给贡献者的清单

> 内置应用（`apps/`：电话、短信、通讯录、设置、相册、商店应用、时钟、计算器等）、示例（`examples/`）和 SDK 里方便应用的部分还没做的事，一件事一条，按对用户的价值排：缺什么、为什么对用按键手机的人要紧、从代码的哪里做起、怎么测、多大。系统（Shell、各个服务、渲染器、网页视图、内核、镜像）不列在这里；哪一条也要系统的一部分，那一条会写明。
> 状态：每一条都**未实现**；写进来的时候都对照过代码。

**给维护者的规则**：做系统时发现的应用层的活，写成这里的一条，当时不做。一条写明缺什么、为什么要紧、从哪里做起、怎么测、多大；不写日期，不作承诺。它放在所属应用的下面，按对用户的价值排。做完一条的人在同一个 PR 里删掉它。这里的节号随条目增删而变：别的文档只链接这个文件，不引用它的节号；文件里面也按标题互相指，不按节号。

## 0. 怎么用这份清单

- **大小**：**小**，一个应用里一两天；**中**，几天，可能还要动第二个应用或 SDK；**大**，要先有设计，会碰到系统的接口：写代码之前先在 issue 里商量好。**适合新手**：不用先懂 Shell 的内部。**按键**：对有键盘、没有触屏的手机最要紧。同样的应用跑在每一部手机上，三部参考机（ref-t9、ref-qwerty、ref-flip）都没有触屏（[24](24-sku-framework.md) §9.2.1）。
- 开始之前：读 [38](38-contributing.md) §1（签名、翻译、文档），并在 issue 里说一声你做哪一条，免得两个人做同一条。
- 测试：修 bug 带一个没修时会失败的测试，新的行为带它自己的测试。Go 应用 `go test ./apps/<应用>`；TypeScript 应用和示例在它的目录里 `kario test`（[34](34-app-tutorial.md) §9）；自测用例加在 `shell/selftest.script`，写进 [13](13-prototype.md) §5 的用例表，用 `make selftest ONLY='<用例名>'` 跑（怎么写见 [40](40-testing.md) §2）。屏幕上的文字经 `tr.T` 或 `tr()`，带 zh-Hans、zh-Hant 和 es（`python3 scripts/i18n-check.py`）。CI 会跑什么：`python3 scripts/ci-plan.py --base origin/main`（[38](38-contributing.md) §7）。
- 只用按键试：`make preview` 是参考机屏幕大小（480×640）的九宫格直板机，`make preview DEVICE=bar-qwerty` 是全键盘的；只用方向键、OK、软键和数字键把每一页走一遍。

| § | 要做的 | 大小 | 适合新手 | 按键 |
|------|------|------|------|------|
| 1.1 | 设置 › 安全：设置 SOS | 中 | | ✓ |
| 1.2 | 设置 › 辅助功能：照实说阅读器有没有声音 | 小 | | ✓ |
| 2.1 | 短信：录一段语音，放进彩信发出去 | 大 | | ✓ |
| 2.2 | 短信：播放彩信里收到的语音和视频 | 中 | | |
| 2.3 | 短信：打开消息里的链接 | 中 | | ✓ |
| 2.4 | 短信：拦截页和搜索只带长列表的一段 | 中 | | |
| 3.1 | 所有应用：特大字号下的页面 | 中 | ✓ | ✓ |
| 3.2 | 所有应用：存储满了还没说清楚的地方 | 小 | ✓ | |
| 4.1 | 时钟：用音乐里的一首当闹铃 | 中 | | |
| 5.1 | 电话：知道系统挂断了通话 | 中 | | ✓ |
| 6.1 | 相册：照片页里删除以后到下一张 | 小 | ✓ | ✓ |
| 6.2 | 相册：网格在最上面时来了新照片 | 小 | ✓ | |
| 7.1 | SDK：现成的列表窗口 | 中 | | |
| 7.2 | SDK：选中的视频的一帧静止画面 | 中 | | |
| 7.3 | KarioUI：`Image` 的 `turn`、`prev`、`next` | 小 | ✓ | |
| 8.1 | 示例：跟着 `audio.route` 走的 TypeScript 通话 | 小 | ✓ | |
| 9.1 | 小程序：`phone.attest` | 中 | | |
| 9.2 | 小程序：宿主的隐私标签写上它要上网 | 小 | ✓ | |
| 9.3 | 小程序：`phone.request` 缺的部分 | 大 | | |

## 1. 设置

### 1.1 安全：设置 SOS

- **缺什么**：SOS（连按五次电源键，[31](31-lock-and-biometrics.md) §14）有五个设置：开或关（`ui.SettingSOS`）、倒数时响不响（`ui.SettingSOSAlarm`）、先打紧急号码再找联系人（`ui.SettingSOSFirst`）、打哪个紧急号码（`ui.SettingSOSNumber`）、最多三个紧急联系人（`ui.SettingSOSContact`）。设置里没有页面改它们，只有 `settings.set` 能改。
- **为什么要紧**：没有这一页，谁也设不了 SOS 先发短信、先打电话的联系人。SOS 首先是给用 ref-t9 和 ref-flip 的老人的。
- **从哪里做起**：`shell/sos.go` 和 `ui/names.go` 里这几个键的注释；页面显示 `settings.get` 的 `sos`（`sos.numbers` 是手机所在地可选的号码），不自己另存一份。新建 `apps/settings/safety.go`，从设置的主列表进去（`apps/settings/main.go` 很多改动都会碰，你的改动要小）；开关行照 `apps/settings/callwaiting.go`（`ui.RoleSwitch`、`Checked`），号码是一个选择列表（`apps/settings/choice.go`），联系人照电话的快速拨号那样从通讯录里选（`apps/dialer/speeddial.go`），每个都能删。`settings.set` 拒绝时（联系人已经有了、是紧急号码、不是电话号码）照 Shell 的原话显示。未成年人模式下每一项改动 Shell 都要家长的 PIN，页面事先说明。
- **怎么测**：`go test ./apps/settings` 里这一页的测试（设一个联系人再删掉、显示拒绝的原因、未成年人模式）；`shell/selftest.script` 里 SOS 用例的旁边加一个自测用例：打开这一页，设一个联系人，删掉，设置恢复原样；新的软键标签和标题过渲染器的宽度测试（`cd paint && cargo test --release fits`：每种语言的每个软键标签和页面标题在两种直板机上都放得下）；文档 [31](31-lock-and-biometrics.md) §14 和 [19](19-core-apps.md)。
- **大小**：中 · 按键。

### 1.2 辅助功能：照实说阅读器有没有声音

- **缺什么**：设置 › 辅助功能在屏幕阅读器下面一直写着「还没有声音：手机里还没有语音引擎，阅读器只把要说的话写进系统日志」（`apps/settings/a11y.go` 的 `a11yNote`）。可是每个镜像里 phone-audiod 的语音服务都有 SVOX Pico：阅读器说英语和西班牙语，只有中文没有声音（[20](20-audio.md) §11）。
- **为什么要紧**：看不见屏幕的人靠阅读器用手机，这句话让他们以为手机不会说话；用中文的人又该知道为什么听不到。
- **从哪里做起**：`programs/audiod/speech.go`（用哪个引擎、有哪些语言；启动时日志写 `speech: SVOX Pico, voices …` 或 `speech: simulated`）。设置经已有的回答拿到引擎和语言；没有哪个回答带着它，就给一个已有的回答加一个可选的字段（新旧两边都能没有它，应用看得见的写进 [22](22-developer-api.md)）。没有引擎：还是原来的意思；Pico：只在手机的语言没有声音时说一句（比如「中文还没有声音：屏幕阅读器只在英语和西班牙语下说话」）；否则什么都不说。
- **怎么测**：`go test ./apps/settings` 里三种情况的测试，在旧代码上失败；加了字段的话，audiod 或 Shell 的测试；`make selftest ONLY='辅助功能'`；文档 [19](19-core-apps.md) §1.4、[20](20-audio.md) §11。
- **大小**：小 · 按键。

## 2. 短信

### 2.1 录一段语音，放进彩信发出去

- **缺什么**：短信应用不能录语音。系统已经有 AMR-NB 的编码（Go 的 `audio/amr`：`amr.NewWriter`、`amr.Encode`，程序 `phone-amrenc`；[11](11-platform-architecture.md) §18.1「录什么」），但只有系统自己能用：应用没有一个调用能从 phone-audiod 录音、拿回 `audio/amr` 交给 `sms.send`。`audio.record` 只给 48 kHz 的原始采样（[22](22-developer-api.md) §4.3），`sms.send` 的 `media` 只收相册里的照片（`media:<id>`，最多 5 个，`shell/mmsshell.go`）。
- **为什么要紧**：在九宫格上打字慢，说一段话快；彩信里的 `audio/amr` 什么手机都能收，对方不用装什么应用。
- **从哪里做起**：分两半。系统的一半先在 issue 里商量：一个新的能力或 `audio.record` 的新版本（[22](22-developer-api.md) §2.3），由 Shell 录音、编码，把录好的交给应用（当文件随回答，[22](22-developer-api.md) §7），或者像照片那样给一个 `sms.send` 的 `media` 收的 ID；只在前台，要 `microphone` 权限；镜像没有 AMR 编码器时（专利开关：`/usr/share/phone/codecs` 的 `patented-encoders:` 一行，Go 的 `media/codecs` 读）就拒绝，应用也不显示这个操作。应用的一半在 `apps/messages/main.go`：会话的「选项」里「录语音」，录音页（时长、停止、重录、发送），发出去是 `audio/amr` 的一部分。phone-audiod 的麦克风现在还是模拟的（真的录音设备**未实现**，[20](20-audio.md)），所以两半都先在开发机上做、先在开发机上测。
- **怎么测**：`go test ./apps/messages`，用假的系统录一段、发出去，部分的类型和大小对；系统那一半在 `shell` 有它自己的测试，包括没有编码器的镜像上拒绝；一个自测用例；文档 [19](19-core-apps.md)、[22](22-developer-api.md) §4.3、[32](32-messaging.md)。
- **大小**：大 · 按键。

### 2.2 播放彩信里收到的语音和视频

- **缺什么**：彩信里收到的图片显示在会话里，收到的语音（`audio/amr`）和视频只显示一行「附件：名字（类型，大小）」，放不了（`apps/messages/main.go` 的消息气泡）。Shell 只把收到的 `image/` 部分放进相册、给它一个 `media`（`shell/mmsshell.go`），别的部分应用拿不到。
- **为什么要紧**：别人发来的语音听不到，对方说了什么就不知道；能发（上一条）不能收，只做了一半。
- **从哪里做起**：系统的一半：让应用能放一条消息里的一部分，比如像图片那样把语音和视频也交给媒体库、给它一个 `media`，之后用已有的 `audio.play {media}` 和 `video.open {media}`（[22](22-developer-api.md) §4.3、§4.6），先在 issue 里商量。应用的一半：气泡里这一部分加「播放」「暂停」，播放时显示进度；通话中、静音模式下怎么办照系统的声音规则（[20](20-audio.md)）。
- **怎么测**：`go test ./apps/messages`：收到语音的彩信，「播放」发出对的调用；`shell` 的测试：这一部分交出去了、别的应用拿不到；文档 [19](19-core-apps.md)、[32](32-messaging.md)。
- **大小**：中。

### 2.3 打开消息里的链接

- **缺什么**：短信里的链接打不开：交给浏览器或者交给声明了它的应用都**未实现**，先要一个让应用请系统打开链接的能力（`link.open`，[22](22-developer-api.md) §1.1，[19](19-core-apps.md)）。
- **为什么要紧**：快递、银行、验证的短信里常有链接；按键手机上没法点，只能一个字一个字抄进浏览器。
- **从哪里做起**：系统的一半：`link.open`，系统照网页和 NFC 标签打开链接那样先问用户（`shell/links.go`；来源 `from` 是发信人的号码，用户看得见，从不悄悄打开），要改的共享文件有 `ui/caps.go`、Shell 的权限表、`go run ./tools/tsgen`、[22](22-developer-api.md) 的表和兼容测试的探针，先在 issue 里商量。应用的一半：`apps/messages/main.go` 找出消息里的链接，消息的「选项」里每个链接一项「打开链接」。
- **怎么测**：`go test ./apps/messages`（找链接：带不带 `https://`、结尾的标点、一条里几个）；`shell` 的测试（`link.open` 先问用户，`from` 是号码）；文档 [22](22-developer-api.md) §1.1 和 [19](19-core-apps.md) 去掉**未实现**。
- **大小**：中 · 按键。

### 2.4 拦截页和搜索只带长列表的一段

- **缺什么**：短信的「拦截」页（拦截的号码、关键词、被拦截号码的会话）还是整个放进一页；搜索用一次 `sms.list` 读出找到的全部，只有页面带一段（[19](19-core-apps.md) §2.3）。
- **为什么要紧**：Shell 一页只留前 1000 个节点；拦截了上千条骚扰短信的人，后面的够不着，每改一下整页重发一次。
- **从哪里做起**：`apps/messages/main.go` 的 `blockedScreen`，照会话列表已经做的那样只带跟着屏幕走的一段（页面的 `view`）；搜索用 `sms.list` 的 `limit` 和 `before` 分页读（[32](32-messaging.md) §4）。SDK 有了现成的列表窗口（「SDK：现成的列表窗口」一条）以后用它。
- **怎么测**：`go test ./apps/messages`：几千条的拦截名单和搜索结果，照 `TestThreadPageStaysUnderTheLimit`，在旧代码上失败。
- **大小**：中。

## 3. 所有应用

### 3.1 特大字号下的页面

- **缺什么**：设置 › 显示与亮度 › 大字号有三档（标准、大、特大），九宫格手机的开机向导里也有这一步（[19](19-core-apps.md) §1.7）。系统的对话框在特大下会折行，但内置应用自己的页面还没有在特大下一页一页看过：截掉的文字（以「…」结尾）、挤掉的副标题、放不下的行都还没人查。
- **为什么要紧**：九宫格手机多半是买给眼睛不好的人的，他们开的正是特大。
- **从哪里做起**：`make preview`（九宫格，480×640），在设置里开特大，一个应用一个应用、一页一页地走。改法：短一点的文字；要整段读的行用 `wrap`（`ui.Node` 的 `Wrap`：标题和副标题折行，不截掉）；TypeScript 应用还可以用 `kario preview` 的 `largeText` 一次看所有的页（[29](29-app-development.md) §5.2）。一个应用一个 PR。
- **怎么测**：软键标签和页面标题由 `cd paint && cargo test --release fits` 查；页面里面的文字没有自动的检查：PR 里附上改之前和改之后的截图，像素基线由维护者重录（`make pixel-baselines`，[40](40-testing.md)）。
- **大小**：中（每个应用小）· 适合新手 · 按键。

### 3.2 存储满了还没说清楚的地方

- **缺什么**：存储满时大多数应用已经由系统说明（`storage.full` 和 `sdk.StorageFull`，[22](22-developer-api.md) §4.14、[19](19-core-apps.md) §1.6），这几处还没有：电话的快速拨号显示「失败：」加原始的错误（`apps/dialer/speeddial.go`）；天气的城市、音乐和贪吃蛇的设置（贪吃蛇的最高分也在里面）、示例 `examples/pay-sample` 的交通卡余额写不进去时只记日志；示例 `examples/hello-ts` 和 `examples/studio-tour` 不看写入的结果（studio-tour 不论写没写进去都提示已保存）；示例 `examples/gems` 付了钱却写不进去时显示「Not bought:」加原始的错误。
- **为什么要紧**：用户不知道是存储满了、该删点东西，以为应用坏了；刚输入的东西还会丢。
- **从哪里做起**：照现成的做：Go 应用照通讯录的 `notKept`（`apps/contacts`）或浏览器的 `keep`（`apps/browser`），TypeScript 照 `examples/karioui-notes` 的 `notSaved`；`sdk.StorageFull` 也认得系统转来的错误文字。
- **怎么测**：每处一个存储满的测试，照通讯录的 `TestNotSavedStorageFull`；`go test ./apps/dialer ./apps/weather ./apps/music ./apps/snake ./examples/pay-sample`，TypeScript 的示例在它的目录里 `kario test`；文档 [19](19-core-apps.md) §1.6 的**未实现**里删掉做完的。
- **大小**：小（每一处）· 适合新手。

## 4. 时钟

### 4.1 用音乐里的一首当闹铃

- **缺什么**：铃声和通知音能选音乐库里的一首（设置 › 声音与振动，`ui.SettingRingtone`、`ui.SettingNotifySound`，[20](20-audio.md) §4），闹钟还只有表里那一种声音（**未实现**）。
- **为什么要紧**：早上叫醒自己，很多人想用自己挑的歌；老手机的铃声（MIDI、RTTTL、iMelody）也已经在音乐库里了。
- **从哪里做起**：`ui.Alarm`（`ui/caps.go`）加一个可选的 `sound`（音乐库曲目的媒体 ID，空是默认的声音），改了 `ui` 要 `go run ./tools/tsgen`；Shell 响闹铃时（`shell/alarm.go` 里 `c.sound("alarm:"+…)`）照铃声那样放这一首，曲目没了或者放不了就用默认的声音并记一行日志（`shell/ringtone.go` 的 `pickedTrack`、`playSound`）；时钟的「编辑闹钟」页（[19](19-core-apps.md) §1.8，`apps/clock/main.go`）加一行「铃声」，选曲照设置的 `apps/settings/ringtone.go`（`media.list@2` 分页读）。
- **怎么测**：`go test ./apps/clock`（选一首、存下、改回默认，照 `apps/clock/edit_test.go`）；`shell` 的测试（闹钟放选的那首；那首删了用默认的声音），照 `shell/ringtone_test.go`；文档 [20](20-audio.md) §4、[19](19-core-apps.md) §1.8。
- **大小**：中。

## 5. 电话

### 5.1 知道系统挂断了通话

- **缺什么**：系统替电话挂断通话时（离开通话页按挂机键、电源键、合上翻盖、通知中心的「挂断」：`shell/cellcall.go` 的 `hangupCellCall`、`hangupCell`），电话应用的 `d.ending` 要等 telephonyd 说通话结束了才设上。紧急呼叫这样挂断以后，待机按的第一个数字只把电话的通话页带回来（「正在紧急呼叫」），这个数字也丢了（`apps/dialer/call.go` 的 `openAdd`、`sosBlocked`）；别的通话，新通话页上的说明是过时的（说会保持通话，或者只能打紧急号码）。
- **为什么要紧**：挂断以后马上拨下一个号码的人（紧急的时候更是这样），第一个键白按了。挂机键、电源键和翻盖正是按键手机的路。
- **从哪里做起**：两条路选一条，在 PR 里说明为什么：一个新事件（`ui/names.go`，再 `go run ./tools/tsgen`），电话收到就设 `d.ending`，通话结束或挂断被拒时清掉；或者让系统的挂断都经过电话。两条都会碰到 Shell（`shell/cellcall.go`）。
- **怎么测**：照 `shell/cellcall_test.go` 的 `TestDigitsAsTheCallEndsOnTheStack`（真的协议栈，telephonyd 用 SIGSTOP 停住）：拨 112、回待机、按挂机键、输入 152 按 OK、SIGCONT，拨出去的是 152；在旧代码上失败。每一条挂断的路（挂机键、电源键、翻盖、通知中心）能便宜地测的各一个单元测试；`go test ./apps/dialer`；文档 [19](19-core-apps.md) §5.1。
- **大小**：中 · 按键。

## 6. 相册

### 6.1 照片页里删除以后到下一张

- **缺什么**：照片页里删除一张以后回到网格，不像 Android 和 iOS 的相册那样接着显示下一张（[19](19-core-apps.md) §2.3）。
- **为什么要紧**：在按键手机上一张一张地清理照片，每删一张都要回网格、再找到下一张、再打开。
- **从哪里做起**：`apps/gallery/main.go` 的照片页（`view:<id>`，「删除」是 `d`）；系统确认删除以后（`media.delete` 总是先问用户，[22](22-developer-api.md) §4.6）打开同一个位置的下一张，删的是最后一张就打开前一张，删光了回网格。
- **怎么测**：`go test ./apps/gallery`：删中间的、最后一张、唯一的一张；用户在确认框里取消时照片页不动。
- **大小**：小 · 适合新手 · 按键。

### 6.2 网格在最上面时来了新照片

- **缺什么**：网格显示着最上面、相册在后台时来了三张以上的新照片（比如用相机拍的），回到相册时屏幕最上面还是原来的第一行，新的一行在屏幕上方，按 ↑ 才看得见：带 `view` 的页面在最上面也按它原来的第一个节点定位。这是从代码推断的，没有测过（[19](19-core-apps.md) §2.3）。
- **为什么要紧**：拍完照回到相册，最新的照片应该就在眼前。
- **从哪里做起**：`apps/gallery/pages.go` 的网格窗口。短信的会话列表遇到过同样的事：它在最上面多一行「会话（N）」，新会话出现在这一行下面（[19](19-core-apps.md) §2.3）；照它做，或者回到前台时把焦点放到第一张。
- **怎么测**：先写一个测试证明有这个问题（`go test ./apps/gallery`，在旧代码上失败），再修。
- **大小**：小 · 适合新手。

## 7. 给应用开发者：SDK 和 KarioUI

### 7.1 SDK：现成的列表窗口

- **缺什么**：通讯录、电话、短信（列表和搜索一份，长会话一份）、聊天示例和相册的网格，各有一份同样的「只带一段，`view` 到了边上换一段」（[19](19-core-apps.md) §2.3）；SDK 里没有现成的，第三方应用要写第七份。
- **为什么要紧**：一个应用不这样做，几千个联系人或者几千条消息时，Shell 一页只留前 1000 个节点，后面的够不着，每打一个字整页重发一次。有了现成的，应用写对的成本就小了。
- **从哪里做起**：先看现有的几份：`apps/contacts/main.go` 的 `window` 和 `viewed`、`apps/dialer/main.go` 的 `listWin`、`examples/chat-sample` 的 `view_test.go`。Go 的 `sdk.ListWindow`：n 个条目上的 [from, to)，带每页多少、提前多少和上限；接页面的 `view` 事件，说什么时候要重建页面；给不发 `view` 的渲染器做前后两行暗的、按 OK 挪动的行。KarioUI（`sdk/ts/karioui`）里一个行为一样的。然后把通讯录、电话和聊天示例改用它；短信有它自己的不同（节点的上限、定时消息在最后），相册的网格合不合适要看了再说。
- **怎么测**：帮手自己的测试（n 为 0、不到一页、到了末尾、`view` 超过末尾、重建时焦点不丢）；三个应用的窗口测试不改照样通过（`TestLongListMovesWithTheView`、`TestThousandsOfContactsOnTheMainPage` 等）；`go test ./sdk/... ./apps/contacts ./apps/dialer ./examples/chat-sample`；改了类型要 `go run ./tools/tsgen`；文档 [22](22-developer-api.md)、[19](19-core-apps.md) §2.3。
- **大小**：中。

### 7.2 SDK：选中的视频的一帧静止画面

- **缺什么**：应用从 `media.pick@2` 拿到一段视频（`kind: "video"`：原样的文件和它的条目 `mime`、`size`、`len_ms`、`w`、`h`，[22](22-developer-api.md) §4.6），但拿不到它的任何一帧：`video.open` 只把画面交给 `media` 节点，应用拿不到像素。系统自己能取：相册网格里视频的缩略图就是 Shell 取的一帧（`shell/thumbs.go`、`shell/video.go` 的 `askVideo`）。
- **为什么要紧**：聊天应用发视频时要给对方一张封面，收的人下载以前就知道是什么；现在应用只能不发封面，或者自己解码（应用里没有解码器，也不该有）。
- **从哪里做起**：在 issue 里先定接口：一个新的能力 `media.thumb`（比如 `{media, max_side}`，把一张 JPEG 当文件随回答交给应用，只给应用看得见的视频），或者在 `media.pick@2` 的条目里带一张静止画面。新能力要改：`ui/caps.go` 的名字和级别（[22](22-developer-api.md) §2.3）、Shell 的权限表（`shell/broker.go`）、`go run ./tools/tsgen`、[22](22-developer-api.md) §4.6 的表，还有兼容测试的一个探针（[22](22-developer-api.md) §11）。
- **怎么测**：`shell` 的测试（应用看得见的视频给一帧，看不见的拒绝，`max_side` 的边界）；Go 和 TypeScript 的 SDK 各一个帮手和它的测试；聊天示例用上它的话，示例的测试。
- **大小**：中。

### 7.3 KarioUI：`Image` 的 `turn`、`prev`、`next`

- **缺什么**：图片节点有 `turn`（系统按手机拿的方向把照片转正，[22](22-developer-api.md) §4.15）和 `prev`、`next`（← → 换上的图片，触屏上手指拖动时从旁边带进来，`ui/proto.go`），Go 应用都能设；KarioUI 的 `Image` 只传 `id`、`src`、`rows` 和 `thumb`（`sdk/ts/karioui/index.ts`），TypeScript 应用只能自己写节点（**未实现**，[22](22-developer-api.md) §4.15）。
- **为什么要紧**：用 TypeScript 写的看图应用，← → 翻照片时没有现成的前后两张，手机横过来照片也不跟着转。
- **从哪里做起**：`sdk/ts/karioui/index.ts` 的 `Image`：选项里加 `turn`、`prev`、`next`，原样写进节点；类型来自 `sdk/ts/ui.d.ts`（`go run ./tools/tsgen` 生成，不手改）。
- **怎么测**：照 `cmd/kario/image_test.go` 的 `TestKarioUIPictures`：节点里带着这三个字段（`go test ./cmd/kario -run KarioUI`）；文档 [22](22-developer-api.md) §4.15 删掉这一处的**未实现**。
- **大小**：小 · 适合新手。

## 8. 示例

### 8.1 跟着 `audio.route` 走的 TypeScript 通话

- **缺什么**：应用自己的通话（`media.call.start`）被来电或别的应用的通话收回声音去向、或者还回来时，系统发事件 `audio.route`（[22](22-developer-api.md) §5，[20](20-audio.md) §4.2），Go 写的聊天示例的「扬声器」跟着变（`examples/chat-sample/main.go`）。TypeScript 的声明已经有了（`sdk/ts/ui.d.ts` 的 `EventName` 里的 `"audio.route"` 和 `AudioRoute`），但没有一个 JS 或 TypeScript 的示例听这个事件，在 JS 应用里也没试过。
- **为什么要紧**：第三方的通话应用多半用 TypeScript 写；没有示例，它们的扬声器开关会和真的声音去向对不上：用户以为开着免提，声音其实在听筒里。
- **从哪里做起**：`examples/` 下一个小的 TypeScript 示例（照 `examples/keepalive-ts` 的布局），或者给已有的 TypeScript 示例加一个通话页：`media.call.start` 开始，`audio.route` 切扬声器，`on("event")` 收到 `audio.route` 时开关跟着变，`media.call.end` 结束；manifest 要 `voip` 和 `microphone`。
- **怎么测**：`kario test` 的用例：假的 Shell 发 `audio.route` 事件（`@kario/test` 的 `app.event(name, value)`），开关跟着变；在 [22](22-developer-api.md) §9.2 提一句这个示例。
- **大小**：小 · 适合新手。

## 9. 小程序宿主

### 9.1 `phone.attest`

- **缺什么**：小程序的网络请求带着宿主写的身份头 `Kario-Mini-Program`，但它没有签名，服务器只能凭连接相信它（[22](22-developer-api.md) §9.5「身份为什么不签名」）。系统已经有设备认证：小程序发起的 `attest.get` 用的是它自己的身份（「宿主 ID/小程序名」，[22](22-developer-api.md) §4.1），服务器给一个随机数，用 `keystore.VerifyAttestation` 核验，重放不了；可是宿主还没把它交给小程序（`phone.attest`，**未实现**）。
- **为什么要紧**：商户的服务器要知道是哪一部手机、哪一个小程序在调它（登录时一次），才敢把会员、订单这类东西交给它。
- **从哪里做起**：`apps/miniapp/runtime.go` 的 `seal`：照它，以小程序自己的身份、不等待、只传要用的参数；`apps/miniapp/runtime.js` 里 JS 一侧的 `phone.attest({nonce})`。宿主的 manifest 要声明 `attest`（现在没有），小程序也要在它的 `app.json` 里声明（照 `keystore`，`p.allows`）。
- **怎么测**：照 `apps/miniapp/seal_test.go`：身份是「宿主/小程序」，没声明的小程序被拒，服务器一侧用 `keystore.VerifyAttestation` 核验通过、换一个随机数就不通过；`go test ./apps/miniapp`；文档 [22](22-developer-api.md) §4.1、§9.5。
- **大小**：中。

### 9.2 宿主的隐私标签写上它要上网

- **缺什么**：小程序宿主（`apps/miniapp`）替小程序上网（`phone.request` 只连商户服务器，[22](22-developer-api.md) §9.5），它的隐私标签还没这么说。
- **为什么要紧**：用户看隐私标签决定用不用；它应该照实说什么离开了手机。
- **从哪里做起**：`apps/miniapp/manifest.json` 加 `privacy`（格式和例子见 [33](33-app-guidelines.md) §3）：哪些数据离开手机（小程序发给商户服务器的请求）、做什么用、和不和用户关联。
- **怎么测**：标签过 `ui.CheckPrivacy`（`kario build`、安装和商店用的同一份检查，[33](33-app-guidelines.md) §3），在 `apps/miniapp` 加一个读它自己 manifest 的测试；`go test ./apps/miniapp`。
- **大小**：小 · 适合新手。

### 9.3 `phone.request` 缺的部分

- **缺什么**：`abort` 和 `complete`、二进制的回答（`responseType: "arraybuffer"`）、上传和下载（`uploadFile`、`downloadFile`）、WebSocket（[22](22-developer-api.md) §9.5）。
- **为什么要紧**：从微信小程序搬过来的小程序常用这些：上传照片、下载票据、订单状态的实时更新。
- **从哪里做起**：`apps/miniapp/request.go`、`apps/miniapp/runtime.js`。每一样先在 issue 里定下它的限制（大小、并发、只连声明的服务器、不跟重定向），和现有的规则一样严（[22](22-developer-api.md) §9.5 的表）；审核规则见 [33](33-app-guidelines.md) §2.6。一样一个 PR。
- **怎么测**：照 `apps/miniapp/request_test.go`（`TestRequestGoesNowhereElse`、`TestRequestAnswerIsBounded` 等）：每一样都连不到别的服务器、有上限、超了就失败。
- **大小**：大。
