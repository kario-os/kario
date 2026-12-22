> English translation of [the Chinese original](../48-app-todo.md). The Chinese text is authoritative; keep both in sync.

# App-layer work for contributors

> What is not done yet in the built-in apps (`apps/`: Phone, Messages, Contacts, Settings, Gallery, the store's app, Clock, Calculator and the rest), the examples (`examples/`) and the SDK's conveniences for apps, one entry per piece of work, ordered by its value to users: what is missing and why it matters to someone with a keypad phone, where to start in the code, how to test it, and how big it is. The system (the Shell, the services, the renderer, the web view, the kernel, the images) is not listed here; where an entry needs a piece of it too, the entry says so.
> Status: every entry is **not implemented**; each was checked against the code when it was written down.

**The rule for maintainers**: app-layer work found while building the system is written down here as an entry instead of being done then. An entry says what is missing and why it matters, where to start, how to test it and how big it is; no dates, no promises. It goes under its app, in the order of its value to users. Whoever finishes an entry deletes it in the same pull request. The section numbers here change as entries come and go: other documents link to this file, never to its section numbers, and entries point to each other by title, not by number.

## 0. How to use this list

- **Size**: **small**, a day or two in one app; **medium**, a few days, perhaps in a second app or the SDK as well; **large**, it needs a design first and touches an interface of the system: agree on it in an issue before writing code. **Good first**: can be done without knowing the Shell's insides first. **Keypad**: matters most on a phone with keys and no touch screen. The same apps run on every phone, and none of the three reference phones (ref-t9, ref-qwerty, ref-flip) has a touch screen ([24](24-sku-framework.md) §9.2.1).
- Before you start: read [38](38-contributing.md) §1 (the sign-off, translations, documents), and say in an issue which entry you are taking, so that two people do not do the same one.
- Tests: a fix comes with a test that fails without it, a new behaviour with tests of its own. Go apps: `go test ./apps/<app>`; TypeScript apps and examples: `kario test` in their directory ([34](34-app-tutorial.md) §9); selftest cases go into `shell/selftest.script` and the case table of [13](13-prototype.md) §5, and run with `make selftest ONLY='<case name>'` (how to write them: [40](40-testing.md) §2). Text on the screen goes through `tr.T` or `tr()`, with zh-Hans, zh-Hant and es (`python3 scripts/i18n-check.py`). What CI will run: `python3 scripts/ci-plan.py --base origin/main` ([38](38-contributing.md) §7).
- Trying it with keys alone: `make preview` is the 12-key bar phone at the reference phones' screen size (480×640), `make preview DEVICE=bar-qwerty` a QWERTY one; go through every page with the arrow keys, OK, the soft keys and the digits alone.

| § | Work | Size | Good first | Keypad |
|------|------|------|------|------|
| 1.1 | Settings › Safety: setting up the SOS | medium | | ✓ |
| 1.2 | Settings › Accessibility: saying truly whether the reader has a voice | small | | ✓ |
| 2.1 | Messages: recording a voice note and sending it in an MMS | large | | ✓ |
| 2.2 | Messages: playing voice notes and videos received in an MMS | medium | | |
| 2.3 | Messages: opening a link in a message | medium | | ✓ |
| 2.4 | Messages: the Blocked page and search carrying only part of a long list | medium | | |
| 3.1 | Every app: pages at Larger text | medium | ✓ | ✓ |
| 3.2 | Every app: the places that still do not say the storage is full | small | ✓ | |
| 4.1 | Clock: an alarm that rings with a track from Music | medium | | |
| 5.1 | Phone: knowing that the system hung a call up | medium | | ✓ |
| 6.1 | Gallery: Delete in the photo view going on to the next photo | small | ✓ | ✓ |
| 6.2 | Gallery: new photos while the grid shows its top | small | ✓ | |
| 7.1 | SDK: a ready-made list window | medium | | |
| 7.2 | SDK: a still frame of a picked video | medium | | |
| 7.3 | KarioUI: `turn`, `prev` and `next` on `Image` | small | ✓ | |
| 8.1 | Examples: a TypeScript call that follows `audio.route` | small | ✓ | |
| 9.1 | Mini-programs: `phone.attest` | medium | | |
| 9.2 | Mini-programs: the host's privacy label saying it goes online | small | ✓ | |
| 9.3 | Mini-programs: the missing parts of `phone.request` | large | | |

## 1. Settings

### 1.1 Safety: setting up the SOS

- **Missing**: the SOS (the power key pressed five times, [31](31-lock-and-biometrics.md) §14) has five settings: on or off (`ui.SettingSOS`), whether the countdown sounds (`ui.SettingSOSAlarm`), the emergency number before the contacts (`ui.SettingSOSFirst`), which emergency number (`ui.SettingSOSNumber`), and up to three emergency contacts (`ui.SettingSOSContact`). No page in Settings changes them; only `settings.set` does.
- **Why it matters**: without this page nobody can set the contacts the SOS texts and calls first. The SOS is meant above all for older people on ref-t9 and ref-flip.
- **Where to start**: `shell/sos.go` and these keys' comment in `ui/names.go`; the page shows `settings.get`'s `sos` (`sos.numbers` is the choice of numbers where the phone is), never a copy of its own. A new `apps/settings/safety.go`, reached from Settings' main list (`apps/settings/main.go`, which many changes touch: keep yours small); switch rows as in `apps/settings/callwaiting.go` (`ui.RoleSwitch`, `Checked`), the number as a choice list (`apps/settings/choice.go`), each contact picked from Contacts the way Phone's speed dial picks one (`apps/dialer/speeddial.go`), and each removable. When `settings.set` refuses (a contact already there, an emergency number, not a phone number), the page shows the Shell's own words. In minor mode the Shell asks for the parent's PIN for each change; the page says so beforehand.
- **Test**: tests of the page in `go test ./apps/settings` (a contact set and removed, a refusal's reason shown, minor mode); a selftest case beside the SOS cases in `shell/selftest.script`: open the page, set a contact, remove it, leave the settings as they were; the new soft-key labels and titles through the renderer's width tests (`cd paint && cargo test --release fits`: every soft-key label and page title in every language fits on both bar phones); the documents [31](31-lock-and-biometrics.md) §14 and [19](19-core-apps.md).
- **Size**: medium · keypad.

### 1.2 Accessibility: saying truly whether the reader has a voice

- **Missing**: Settings › Accessibility always says under the screen reader "No voice yet: the phone has no speech engine, so the reader writes what it would say into the system log" (`a11yNote` in `apps/settings/a11y.go`). Yet phone-audiod's speech service has SVOX Pico in every image: the reader speaks English and Spanish, and only Chinese has no voice ([20](20-audio.md) §11).
- **Why it matters**: people who cannot see the screen use the phone through the reader, and this line tells them the phone cannot speak; people using Chinese should learn why they hear nothing.
- **Where to start**: `programs/audiod/speech.go` (which engine and which languages; at start its log says `speech: SVOX Pico, voices …` or `speech: simulated`). Settings gets the engine and its languages through an existing answer; if no answer carries them, add an optional field to one (either side may lack it, old or new; one apps can see is named in [22](22-developer-api.md)). No engine: the old meaning; Pico: a line only when the phone's language has no voice (such as "Chinese has no voice yet: the screen reader speaks only in English and Spanish"); otherwise nothing.
- **Test**: tests of the three cases in `go test ./apps/settings`, failing on the old code; with a new field, audiod's or the Shell's tests for it; `make selftest ONLY='辅助功能'`; the documents [19](19-core-apps.md) §1.4 and [20](20-audio.md) §11.
- **Size**: small · keypad.

## 2. Messages

### 2.1 Recording a voice note and sending it in an MMS

- **Missing**: Messages cannot record a voice note. The system has AMR-NB's encoder (Go's `audio/amr`: `amr.NewWriter`, `amr.Encode`, and the program `phone-amrenc`; [11](11-platform-architecture.md) §18.1, "What records"), but only the system can use it: no call lets an app record from phone-audiod and get `audio/amr` back to hand to `sms.send`. `audio.record` gives raw 48 kHz samples only ([22](22-developer-api.md) §4.3), and `sms.send`'s `media` takes only photos of the library (`media:<id>`, at most 5, `shell/mmsshell.go`).
- **Why it matters**: typing on a 12-key pad is slow, saying it is quick; an `audio/amr` in an MMS is received by every phone, with nothing for the other person to install.
- **Where to start**: two halves. The system's half, agreed in an issue first: a new capability or a new version of `audio.record` ([22](22-developer-api.md) §2.3) where the Shell records and encodes and hands the recording to the app (as a file with the reply, [22](22-developer-api.md) §7) or, as with photos, gives it an ID `sms.send`'s `media` takes; in the foreground only, with the `microphone` permission; refused where the image has no AMR encoder (the patent switch: the `patented-encoders:` line of `/usr/share/phone/codecs`, which Go's `media/codecs` reads), and the app then does not offer it. The app's half in `apps/messages/main.go`: "Record a voice note" in a conversation's Options, a recording page (the length, stop, record again, send), sent as an `audio/amr` part. phone-audiod's microphone is still simulated (a real recording device is **not implemented**, [20](20-audio.md)), so both halves are built and tested on the developer machine first.
- **Test**: `go test ./apps/messages` recording one against a fake system and sending it, the part's type and size right; the system's half with tests of its own in `shell`, a refusal on an image without the encoder included; a selftest case; the documents [19](19-core-apps.md), [22](22-developer-api.md) §4.3 and [32](32-messaging.md).
- **Size**: large · keypad.

### 2.2 Playing voice notes and videos received in an MMS

- **Missing**: pictures received in an MMS show in the conversation, but a voice note (`audio/amr`) or a video shows only a line "Attachment: name (type, size)" and cannot be played (the message bubble in `apps/messages/main.go`). The Shell puts only a received `image/` part into the media library and gives it a `media` (`shell/mmsshell.go`); the app cannot reach the other parts.
- **Why it matters**: a voice note nobody can hear is a message lost; sending them (the entry above) without playing them is half the work.
- **Where to start**: the system's half, agreed in an issue first: a way for the app to play one part of a message, for instance handing voice notes and videos to the media library as pictures are, with a `media`, then the existing `audio.play {media}` and `video.open {media}` ([22](22-developer-api.md) §4.3, §4.6). The app's half: "Play" and "Pause" on that part of the bubble, its progress while it plays; calls in progress and silent mode as the system's sound rules have them ([20](20-audio.md)).
- **Test**: `go test ./apps/messages`: an MMS with a voice note received, "Play" making the right call; `shell`'s tests: the part handed over, and no other app reaching it; the documents [19](19-core-apps.md) and [32](32-messaging.md).
- **Size**: medium.

### 2.3 Opening a link in a message

- **Missing**: a link in a text message cannot be opened: handing it to the browser or to the app that declared it is **not implemented**, and first needs a capability for an app to ask the system to open a link (`link.open`, [22](22-developer-api.md) §1.1, [19](19-core-apps.md)).
- **Why it matters**: delivery, bank and sign-in messages often carry a link; on a keypad phone there is nothing to tap, and the link has to be copied into the browser by hand.
- **Where to start**: the system's half: `link.open`, the system asking the user first as it does for web pages and NFC tags (`shell/links.go`; `from` is the sender's number, shown to the user, never opened silently); the shared places it touches are `ui/caps.go`, the Shell's permission table, `go run ./tools/tsgen`, the tables of [22](22-developer-api.md) and a probe of the compatibility suite: agree on it in an issue first. The app's half: `apps/messages/main.go` finds the links in a message, and its Options get "Open link" for each.
- **Test**: `go test ./apps/messages` (finding links: with and without `https://`, punctuation at the end, several in one message); `shell`'s tests (`link.open` asks the user first, `from` is the number); the **not implemented** taken out of [22](22-developer-api.md) §1.1 and [19](19-core-apps.md).
- **Size**: medium · keypad.

### 2.4 The Blocked page and search carrying only part of a long list

- **Missing**: Messages' Blocked page (blocked numbers, words, the blocked numbers' conversations) still carries everything in one page; search reads all it finds in one `sms.list`, and only its page carries a part ([19](19-core-apps.md) §2.3).
- **Why it matters**: the Shell keeps only a page's first 1000 nodes; for someone who has blocked a thousand spam messages the rest is out of reach, and each change sends the whole page again.
- **Where to start**: `blockedScreen` in `apps/messages/main.go`, carrying only the part that follows the screen (the page's `view`) as the conversation list already does; search reading by pages with `sms.list`'s `limit` and `before` ([32](32-messaging.md) §4). Once the SDK has a ready-made list window (the entry "SDK: a ready-made list window"), use it.
- **Test**: `go test ./apps/messages`: a block list and search results of thousands, as `TestThreadPageStaysUnderTheLimit` does, failing on the old code.
- **Size**: medium.

## 3. Every app

### 3.1 Pages at Larger text

- **Missing**: Settings › Display and brightness › Large text has three steps (Standard, Large, Larger), and the 12-key phones' setup wizard has the step too ([19](19-core-apps.md) §1.7). The system's dialogs wrap at Larger, but the built-in apps' own pages have not been gone through page by page at Larger: nobody has looked for text cut short (ending in "…"), subtitles pushed out or rows that do not fit.
- **Why it matters**: 12-key phones are mostly bought for eyes that need help, and Larger is just what their users turn on.
- **Where to start**: `make preview` (the 12-key phone, 480×640), Larger turned on in Settings, then app by app and page by page. The fixes: shorter text; `wrap` for rows to be read whole (`Wrap` on `ui.Node`: the title and subtitle wrap instead of being cut); a TypeScript app can also show all its pages at once with `kario preview`'s `largeText` ([29](29-app-development.md) §5.2). One pull request per app.
- **Test**: soft-key labels and page titles are checked by `cd paint && cargo test --release fits`; the text inside a page has no automatic check: put screenshots from before and after in the pull request, and the maintainers record the pixel baselines again (`make pixel-baselines`, [40](40-testing.md)).
- **Size**: medium (small per app) · good first · keypad.

### 3.2 The places that still do not say the storage is full

- **Missing**: when the storage is full most apps already have the system say so (`storage.full` and `sdk.StorageFull`, [22](22-developer-api.md) §4.14, [19](19-core-apps.md) §1.6); these places do not yet: Phone's speed dial shows "Failed:" and the raw error (`apps/dialer/speeddial.go`); Weather's city, Music's and Snake's settings (Snake's best score among them) and the transit card balance of `examples/pay-sample` are only logged when they cannot be written; the examples `examples/hello-ts` and `examples/studio-tour` never look at the write's result (studio-tour says "Saved “…”" whether the write went through or not); the example `examples/gems` shows "Not bought:" and the raw error for a paid buy it could not write.
- **Why it matters**: the user does not learn that the storage is full and something should be deleted, and takes the app for broken; what was just typed may be lost too.
- **Where to start**: copy what is there: a Go app as Contacts' `notKept` (`apps/contacts`) or the Browser's `keep` (`apps/browser`), TypeScript as `notSaved` in `examples/karioui-notes`; `sdk.StorageFull` also knows the error text the system passes on.
- **Test**: a full-storage test for each place, as Contacts' `TestNotSavedStorageFull`; `go test ./apps/dialer ./apps/weather ./apps/music ./apps/snake ./examples/pay-sample`, the TypeScript examples with `kario test` in their directory; what is done taken out of the **not implemented** of [19](19-core-apps.md) §1.6.
- **Size**: small (each place) · good first.

## 4. Clock

### 4.1 An alarm that rings with a track from Music

- **Missing**: the ringtone and the notification sound can be a track of the music library (Settings › Sound and vibration, `ui.SettingRingtone`, `ui.SettingNotifySound`, [20](20-audio.md) §4); the alarm still has only the table's one sound (**not implemented**).
- **Why it matters**: many people want to wake up to a song they chose; the older phones' ringtones (MIDI, RTTTL, iMelody) are in the music library already.
- **Where to start**: an optional `sound` on `ui.Alarm` (`ui/caps.go`: a music library track's media ID, empty for the default sound), with `go run ./tools/tsgen` after the change to `ui`; the Shell, ringing an alarm (`c.sound("alarm:"+…)` in `shell/alarm.go`), plays that track as it does the ringtone, and the default sound with a line in the log when the track is gone or cannot be played (`pickedTrack` and `playSound` in `shell/ringtone.go`); Clock's "Edit alarm" page ([19](19-core-apps.md) §1.8, `apps/clock/main.go`) gets a "Sound" row, the track picked as in Settings' `apps/settings/ringtone.go` (reading `media.list@2` by pages).
- **Test**: `go test ./apps/clock` (a track picked, kept, set back to the default, as in `apps/clock/edit_test.go`); `shell`'s tests (the alarm plays the track picked; the default sound once that track is deleted), as `shell/ringtone_test.go`; the documents [20](20-audio.md) §4 and [19](19-core-apps.md) §1.8.
- **Size**: medium.

## 5. Phone

### 5.1 Knowing that the system hung a call up

- **Missing**: when the system hangs a call up rather than Phone (the end key or the power key away from the call screen, the flip's lid closed, the notification centre's "Hang up": `hangupCellCall` and `hangupCell` in `shell/cellcall.go`), Phone's `d.ending` is set only once telephonyd says the call ended. After an emergency call is hung up this way, the first digit typed on standby only brings back Phone's call screen ("An emergency call is in progress"), and the digit is lost (`openAdd` and `sosBlocked` in `apps/dialer/call.go`); for other calls, the New call page's note is stale (it says the call will be held, or that only emergency numbers can be called).
- **Why it matters**: someone who hangs up and dials the next number at once (above all in an emergency) loses the first key. The end key, the power key and the lid are a keypad phone's own ways.
- **Where to start**: choose one of two ways and say why in the pull request: a new event (`ui/names.go`, then `go run ./tools/tsgen`) on which Phone sets `d.ending`, cleared when the call ends or the hang-up is refused; or every hang-up of the system going through Phone. Either touches the Shell (`shell/cellcall.go`).
- **Test**: as `TestDigitsAsTheCallEndsOnTheStack` in `shell/cellcall_test.go` (the real stack, telephonyd held with SIGSTOP): dial 112, go to standby, press the end key, type 152 and OK, SIGCONT: 152 is dialled; failing on the old code. A unit test for each way of hanging up (the end key, the power key, the lid, the notification centre) where it is cheap; `go test ./apps/dialer`; the document [19](19-core-apps.md) §5.1.
- **Size**: medium · keypad.

## 6. Gallery

### 6.1 Delete in the photo view going on to the next photo

- **Missing**: deleting a photo in the photo view goes back to the grid, not on to the next photo as Android's and iOS' galleries do ([19](19-core-apps.md) §2.3).
- **Why it matters**: clearing out photos one by one on a keypad phone, each delete means back to the grid, finding the next one and opening it.
- **Where to start**: the photo view in `apps/gallery/main.go` (`view:<id>`, "Delete" on `d`); once the system has confirmed the delete (`media.delete` always asks the user first, [22](22-developer-api.md) §4.6), open the next photo in the same place, the one before when the last was deleted, and the grid when none is left.
- **Test**: `go test ./apps/gallery`: deleting one in the middle, the last, the only one; the photo view staying as it was when the user cancels in the confirmation.
- **Size**: small · good first · keypad.

### 6.2 New photos while the grid shows its top

- **Missing**: with the grid showing its top and the Gallery in the background, 3 or more new photos (a few taken with the camera, say) leave the old first row at the screen's top as it comes back, the new row above the screen until ↑: a page with `view` is anchored by its first node at its top too. This is inferred from the code and not tested ([19](19-core-apps.md) §2.3).
- **Why it matters**: back in the Gallery after taking photos, the newest should be in front of the user.
- **Where to start**: the grid's window in `apps/gallery/pages.go`. Messages' conversation list met the same thing: it has a line "Conversations (N)" at its top, and a new conversation comes under it ([19](19-core-apps.md) §2.3); do the same, or put the focus on the first photo when the app comes to the front.
- **Test**: first a test showing the problem (`go test ./apps/gallery`, failing on the old code), then the fix.
- **Size**: small · good first.

## 7. For app developers: the SDK and KarioUI

### 7.1 SDK: a ready-made list window

- **Missing**: Contacts, Phone, Messages (one for its list and search, one for long conversations), the chat sample and the Gallery's grid each have their own copy of the same "carry only a part, move it when `view` reaches its edge" ([19](19-core-apps.md) §2.3); the SDK has nothing ready, so a third-party app writes a seventh.
- **Why it matters**: an app that does not do it loses the end of its list with thousands of contacts or messages (the Shell keeps only a page's first 1000 nodes) and sends the whole page again at each key typed. With one ready-made, getting it right costs an app little.
- **Where to start**: the copies there are first: `window` and `viewed` in `apps/contacts/main.go`, `listWin` in `apps/dialer/main.go`, `view_test.go` of `examples/chat-sample`. Go's `sdk.ListWindow`: a slice [from, to) over n entries, with a page, a lead and a maximum; it takes the page's `view` event and says when the page must be built again; for renderers that send no `view`, the dim lines before and after that move the slice with OK. Its counterpart in KarioUI (`sdk/ts/karioui`) behaving the same. Then Contacts, Phone and the chat sample moved onto it; Messages has its own differences (the node cap, scheduled messages at the end), and whether the Gallery's grid fits is to be seen.
- **Test**: the helper's own tests (n of 0, under a page, the end reached, a `view` past the end, the focus kept across a rebuild); the three apps' window tests passing unchanged (`TestLongListMovesWithTheView`, `TestThousandsOfContactsOnTheMainPage` and the others); `go test ./sdk/... ./apps/contacts ./apps/dialer ./examples/chat-sample`; `go run ./tools/tsgen` if types change; the documents [22](22-developer-api.md) and [19](19-core-apps.md) §2.3.
- **Size**: medium.

### 7.2 SDK: a still frame of a picked video

- **Missing**: an app gets a video from `media.pick@2` (`kind: "video"`: the file as it is and its entry, `mime`, `size`, `len_ms`, `w`, `h`, [22](22-developer-api.md) §4.6) but none of its frames: `video.open` hands the picture only to a `media` node, and the app gets no pixels. The system can take one: the Gallery's grid shows a video by a frame the Shell takes (`shell/thumbs.go`, `askVideo` in `shell/video.go`).
- **Why it matters**: a chat app sending a video gives the other person a poster, so that they know what it is before it downloads; today an app can only send none, or decode the video itself (an app has no decoder, and should not).
- **Where to start**: agree on the interface in an issue first: a new capability `media.thumb` (`{media, max_side}`, say, handing over a JPEG as a file with the reply, only for a video the app can see), or a still frame in `media.pick@2`'s entry. A new capability means: its name and level in `ui/caps.go` ([22](22-developer-api.md) §2.3), the Shell's permission table (`shell/broker.go`), `go run ./tools/tsgen`, the table of [22](22-developer-api.md) §4.6, and a probe of the compatibility suite ([22](22-developer-api.md) §11).
- **Test**: `shell`'s tests (a frame of a video the app can see, a refusal for one it cannot, `max_side`'s bounds); a helper with its tests in the Go and TypeScript SDKs; the chat sample's tests if it uses it.
- **Size**: medium.

### 7.3 KarioUI: `turn`, `prev` and `next` on `Image`

- **Missing**: an image node has `turn` (the system turns the photo upright as the phone is held, [22](22-developer-api.md) §4.15) and `prev` and `next` (the pictures ← and → put in its place, which a finger dragging it sideways on a touch phone brings in beside it, `ui/proto.go`), all of which a Go app can set; KarioUI's `Image` passes on only `id`, `src`, `rows` and `thumb` (`sdk/ts/karioui/index.ts`), so a TypeScript app writes the node itself (**not implemented**, [22](22-developer-api.md) §4.15).
- **Why it matters**: a picture viewer written in TypeScript has no pictures ready before and after for ← and →, and its photo does not turn with the phone.
- **Where to start**: `Image` in `sdk/ts/karioui/index.ts`: `turn`, `prev` and `next` among its options, written into the node as they are; the types come from `sdk/ts/ui.d.ts` (made by `go run ./tools/tsgen`, never edited by hand).
- **Test**: as `TestKarioUIPictures` in `cmd/kario/image_test.go`: the node carries the three fields (`go test ./cmd/kario -run KarioUI`); this **not implemented** taken out of [22](22-developer-api.md) §4.15.
- **Size**: small · good first.

## 8. Examples

### 8.1 A TypeScript call that follows `audio.route`

- **Missing**: when an app's own call (`media.call.start`) has its sound taken back by an incoming call or another app's call, or is given it back, the system sends the event `audio.route` ([22](22-developer-api.md) §5, [20](20-audio.md) §4.2), and the Go chat sample's "Speaker" follows it (`examples/chat-sample/main.go`). The TypeScript declarations are there (`"audio.route"` in `EventName` and `AudioRoute`, `sdk/ts/ui.d.ts`), but no JS or TypeScript example listens to the event, and it was never tried in a JS app.
- **Why it matters**: third-party calling apps are mostly written in TypeScript; with no example, their speaker switch can disagree with where the sound really is: the user thinks the speaker is on while the sound is in the earpiece.
- **Where to start**: a small TypeScript example under `examples/` (laid out as `examples/keepalive-ts`), or a call page in an existing TypeScript example: `media.call.start` to start, `audio.route` to switch the speaker, `on("event")` with `audio.route` moving the switch, `media.call.end` to end; the manifest needs `voip` and `microphone`.
- **Test**: a `kario test` case: the fake Shell sends the `audio.route` event (`app.event(name, value)` of `@kario/test`) and the switch follows it; a line about the example in [22](22-developer-api.md) §9.2.
- **Size**: small · good first.

## 9. The mini-program host

### 9.1 `phone.attest`

- **Missing**: a mini-program's network requests carry the identity header `Kario-Mini-Program` the host writes, but it is not signed, and the server can trust it only as far as the connection ([22](22-developer-api.md) §9.5, "Why the identity is not signed"). The system has device attestation already: an `attest.get` a mini-program makes uses its own identity ("host ID/mini-program name", [22](22-developer-api.md) §4.1), and the server gives a nonce and checks with `keystore.VerifyAttestation`, so it cannot be replayed; but the host does not hand it to mini-programs yet (`phone.attest`, **not implemented**).
- **Why it matters**: a merchant's server needs to know which phone and which mini-program is calling it (once, at sign-in) before it trusts it with a membership, orders and the like.
- **Where to start**: `seal` in `apps/miniapp/runtime.go`: as it does, under the mini-program's own identity, without waiting, passing only the arguments needed; `phone.attest({nonce})` on the JS side in `apps/miniapp/runtime.js`. The host's manifest must declare `attest` (it does not yet), and the mini-program in its `app.json` too (as `keystore`, `p.allows`).
- **Test**: as `apps/miniapp/seal_test.go`: the identity is "host/mini-program", a mini-program that did not declare it is refused, and on the server's side `keystore.VerifyAttestation` passes, failing with another nonce; `go test ./apps/miniapp`; the documents [22](22-developer-api.md) §4.1 and §9.5.
- **Size**: medium.

### 9.2 The host's privacy label saying it goes online

- **Missing**: the mini-program host (`apps/miniapp`) goes online for its mini-programs (`phone.request` reaches only the merchant server, [22](22-developer-api.md) §9.5), and its privacy label does not say so yet.
- **Why it matters**: people read a privacy label to decide whether to use an app; it should say truly what leaves the phone.
- **Where to start**: `privacy` in `apps/miniapp/manifest.json` (its form and an example in [33](33-app-guidelines.md) §3): which data leaves the phone (the mini-programs' requests to the merchant server), what for, and whether it is linked to the user.
- **Test**: the label through `ui.CheckPrivacy` (the check `kario build`, installing and the store use, [33](33-app-guidelines.md) §3), with a test in `apps/miniapp` reading its own manifest; `go test ./apps/miniapp`.
- **Size**: small · good first.

### 9.3 The missing parts of `phone.request`

- **Missing**: `abort` and `complete`, binary answers (`responseType: "arraybuffer"`), uploads and downloads (`uploadFile`, `downloadFile`), and WebSocket ([22](22-developer-api.md) §9.5).
- **Why it matters**: mini-programs moved over from WeChat use them often: uploading a photo, downloading a ticket, an order's status as it changes.
- **Where to start**: `apps/miniapp/request.go` and `apps/miniapp/runtime.js`. For each, first agree on its limits in an issue (size, concurrency, only the declared server, no redirects), as strict as the present rules (the table of [22](22-developer-api.md) §9.5); the review rule is in [33](33-app-guidelines.md) §2.6. One pull request each.
- **Test**: as `apps/miniapp/request_test.go` (`TestRequestGoesNowhereElse`, `TestRequestAnswerIsBounded` and the others): none of them reaches another server, each has a limit, and going over it fails.
- **Size**: large.
