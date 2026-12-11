# Implementation — `f05-discussion`

Phạm vi: [scope.md](scope.md). Code: `netcentricproject/mangahub/`. Người làm: Agent chính (thay vai Agent 2).

## 1. Ánh xạ yêu cầu → code → bằng chứng

| ID | Nguồn | Yêu cầu | Code | Bằng chứng (test / live) |
|---|---|---|---|---|
| F05-1 | PDF tr.3 F05; tr.4 `GET /ws`; CLAUDE.md §4 F05 | `/ws` thiếu/sai JWT → 401, không upgrade | `internal/httpapi/router.go` (`/ws` sau `tokens.Middleware()`); `internal/auth/auth.go` `ParseUser`, `Username`; `wshub.jsonError` (upgrade lỗi → JSON) | `TestWSUpgradeNeedsValidJWT` (không token, rác, hết hạn, sai key → 401 JSON + `ErrBadHandshake`; GET thường có JWT → 400 JSON); live §1 |
| F05-2 | CLAUDE.md §4 F05 | Hub register/unregister/broadcast, an toàn concurrency | `internal/wshub/wshub.go`: `Hub.mu` bảo vệ `clients`, `rooms`, `client.rooms`; `removeLocked`, `broadcast`, `queueLocked` | `TestConcurrentClients` (8 client × 20 tin + 10 client vào/ra cùng lúc), cả suite `-race` sạch |
| F05-3 | PDF tr.3 F05 | Alice ↔ Bob trong `general` nhận ngay; TUI vẫn tương tác được | `internal/tui/chat.go` (`chatLoop`, `chatSession`, `readChat` chạy ngoài event loop, cập nhật qua `App.ui`) | `TestChatBetweenTUIs` (3 app tview thật + backend thật); `TestWSChatThroughRouter`; live §2 |
| F05-4 | PDF tr.3 F05; CLAUDE.md §4 F05 | Charlie ở room khác không thấy tin `general`; membership kiểm ở server | `broadcast`: chỉ relay khi `h.clients[c] && c.rooms[room]`, chỉ gửi cho `h.rooms[room]`; `From` lấy từ JWT, bỏ trường `from` client gửi | `TestChatReachesOnlyRoomMembers`, `TestMembershipIsCheckedByServer` (gửi vào room chưa join → `error`, không ai nhận; leave → hết nhận), `TestChatBetweenTUIs`; live §2, §3 |
| F05-5 | PDF tr.3 F05; CLAUDE.md §4 F05 | Client thoát → bị xóa khỏi room, Hub vẫn chạy | `readPump` defer `unregister` → `removeLocked` (xóa khỏi mọi room, xóa room rỗng, đóng `send`) → `writePump` đóng conn | `TestDisconnectedClientIsRemoved` (đóng TCP đột ngột, members 2 → 1, client mới vẫn chat được), `TestOversizedFrameClosesOnlyThatClient`, `TestChatBetweenTUIs` (bob thoát, alice vẫn chat); live §4 |
| F05-6 | CLAUDE.md §4 F05 | Ping/pong + deadline; conn chết bị phát hiện và dọn | `writePump` ping mỗi `pongWait*9/10`, write deadline 5 s; `readPump` read deadline `pongWait` (30 s), gia hạn khi nhận pong; `SetReadLimit(4096)` | `TestUnresponsiveClientIsDroppedByPingPong` (`pongWait` = 300 ms: client không đọc → bị gỡ; client có đọc vẫn ở lại) |
| N05 | PDF tr.4 "Message contract" | WS JSON có `room`; `chat`, `join`, `leave` | `internal/protocol/chat.go` (`ChatMessage`, `ValidRoom`, `ValidChatText`) dùng chung server + TUI | `TestProtocolMessageShape` (`{"type":"chat","room":"general","text":"..."}`), `TestBadMessagesGetErrorAndKeepConnection` |
| T05 | PDF tr.1–2 | `gorilla/websocket`, không polling | `go.mod` `github.com/gorilla/websocket v1.5.3`; server `websocket.Upgrader`, TUI `websocket.Dialer` | build + mọi test WS |
| A06 (WS) | CLAUDE.md §3 | Shutdown đóng cả kết nối WS | `cmd/backend/main.go` `chat.Close()` sau `srv.Shutdown` (Shutdown không theo dõi conn đã hijack) | `TestCloseDisconnectsClientsAndRefusesNewOnes`; live §5 (CTRL_BREAK → client nhận close 1000, backend exit 0 sau 20 ms) |

## 2. Thiết kế và lý do

- **Xác thực trước upgrade bằng middleware có sẵn.** `/ws` dùng chung `tokens.Middleware()` với các route khác, nên thiếu/sai token trả 401 JSON giống hệt HTTP API và không bao giờ upgrade. TUI gửi `Authorization: Bearer` trong handshake (không phải browser nên đặt header được), token không nằm trong URL/log.
- **Tên người gửi lấy từ JWT.** Thêm `Tokens.ParseUser` trả cả claim `username`; `Parse` cũ gọi lại nó nên TCP/UDP không đổi. Trường `from` do client gửi bị bỏ qua (test gửi `"from":"mallory"` → nhận `"from":"alice"`).
- **Hub dùng mutex thay vì goroutine trung tâm.** Một `sync.Mutex` giữ `clients`, `rooms` và `client.rooms`. Không cần goroutine `Run` riêng nên không phải lo dừng nó khi shutdown. Gửi luôn không chặn (`select … default`), nên giữ lock không bao giờ phải chờ mạng.
- **Một chỗ duy nhất đóng `send`:** `removeLocked` (idempotent, kiểm `h.clients[c]`). `readPump` kết thúc → unregister; `writePump` lỗi → đóng conn → `readPump` lỗi → unregister. Cả hai đường đều dọn đúng một lần.
- **Membership kiểm ở server.** Chat chỉ được relay nếu người gửi đã join room đó; ngược lại trả `error` cho người gửi. Tin chat gửi cho mọi thành viên, kể cả người gửi: đó là xác nhận server đã nhận tin (khác với TCP progress, nơi session gửi không nhận lại event).
- **Validate ở server:** room 1–32 ký tự `a-z 0-9 - _` (một room không thể có hai cách viết), text 1–500 ký tự UTF-8 hợp lệ và không toàn khoảng trắng, frame tối đa 4096 byte (frame lớn hơn → gorilla đóng conn đó). Input sai trả `error`, conn vẫn mở.
- **Ping/pong:** server ping mỗi 27 s, client không trả pong trong 30 s thì bị gỡ. Gorilla phía TUI tự trả pong khi đang đọc (`readChat` luôn đọc).
- **TUI:** `chatSession` là goroutine duy nhất ghi conn (lấy từ `chatOut`, buffer 32), `readChat` là goroutine duy nhất đọc; cả hai dừng trước khi `chatSession` trả về, nên Ctrl+Q không để lại goroutine. Khi offline, gửi tin bị từ chối kèm thông báo thay vì xếp hàng. Mỗi lần (re)connect tự join lại room đang chọn. Reconnect dùng backoff 1 s → 10 s như TCP.

## 3. Lỗi thật đã điều tra (symptom → cause → fix → retest)

**BUG-F05-1 — hub đóng nhầm client còn khỏe khi có burst tin nhắn**
- **Symptom:** `TestConcurrentClients` FAIL 3/3 lần (`-race -count=3`): một số client nhận `websocket: close 1000 (normal)` sau 42–118/160 tin, các client còn lại timeout chờ tin của người gửi đã bị đóng.
- **Cause:** `sendBuffer = 32`. 8 người gửi × 20 tin đổ 160 frame vào mỗi client gần như cùng lúc; `writePump` (chạy chậm hơn dưới race detector) không kịp rút, channel đầy, và quy tắc "buffer đầy → gỡ client" đóng cả những client vẫn đang đọc bình thường.
- **Fix:** giữ quy tắc của đề (đầy buffer → unregister) nhưng nâng `sendBuffer` lên 256 (tối đa ~150 KB/client với tin 500 ký tự). Client thật sự chết vẫn bị gỡ, qua ping/pong hoặc write deadline.
- **Retest:** `go test -race -count=5 ./internal/wshub/` PASS; cả suite `-race` PASS.

**BUG-F05-2 — data race trong màn Discussion**
- **Symptom:** `go test -race ./...` FAIL ở `TestChatDisconnectShownInStatus`: `DATA RACE` trên `tview.(*TextView).ScrollToEnd`, hai goroutine đều được tạo từ `TextView.Draw`.
- **Cause:** code gọi `ScrollToEnd` trong `SetChangedFunc`. tview gọi handler đó trong một goroutine riêng lúc `Draw`, tức là ngoài event loop, vi phạm quy tắc chỉ cập nhật widget trên UI goroutine (CLAUDE.md §8).
- **Fix:** bỏ `SetChangedFunc`; `chatLine` (luôn chạy trên UI goroutine) gọi `ScrollToEnd` ngay sau khi ghi.
- **Retest:** `go test -race -count=5 -run Chat ./internal/tui/` PASS; cả suite `-race` PASS.

## 3b. Lỗi do Agent 3 tìm ra và cách sửa

Chi tiết tái hiện xem [verification.md](verification.md).

- **R1 (Medium, F05-4/N05): giả mạo người gửi.** `ValidChatText` nhận cả ký tự điều khiển, nên mallory gửi được `"hi\n21:12:29 alice: ..."` và TUI vẽ nó thành một dòng trông như do alice gửi. **Sửa:** `protocol.ValidChatText` từ chối mọi `unicode.IsControl`. Việc kiểm nằm ở server, tức là ranh giới tin cậy. Thông báo lỗi đổi thành `text must be 1-500 characters with no control characters`. Đã thêm case `\n` và `\u001b` vào `TestBadMessagesGetErrorAndKeepConnection`. `TestReviewChatTextCannotFakeAnotherSender` của Agent 3 FAIL trước khi sửa, PASS sau khi sửa.
- **L1 (Low, N05): `maxFrame` 4096 quá nhỏ cho text hợp lệ khi viết dạng JSON escape.** 500 emoji viết dạng cặp `\uXXXX` dài khoảng 6 KB. **Sửa:** nâng `maxFrame` lên 8192.
- **L2 (Low): đổi room khi `chatOut` chỉ còn 1 chỗ trống.** Lúc đó `leave` được gửi còn `join` bị từ chối. **Sửa:** `switchRoom` kiểm còn ít nhất 2 chỗ rồi mới xếp cả hai; nếu không đủ thì báo `Chat is busy, room not changed.` Chỉ UI goroutine gửi vào `chatOut`, nên số chỗ trống không thể giảm giữa lúc kiểm và lúc gửi.
- **Ngoài F05: test F01 flaky.** `TestProtectedRouteRejectsBadTokens/tampered` FAIL 1 lần (`got 200, want 401`) khi chạy lại toàn suite.
  - **Cause:** test thay 2 ký tự cuối của token bằng `xx`. Ký tự base64url cuối của HMAC 32 byte chỉ mang 4 bit dữ liệu (2 bit còn lại là padding, decoder bỏ qua). Vì vậy đôi khi chữ ký vẫn giải mã ra đúng bytes cũ và token thực chất không bị sửa. Đây là lỗi của test, không phải của sản phẩm.
  - **Fix:** đổi ký tự *đầu* của chữ ký.
  - **Retest:** `-count=20` PASS.

## 4. Cách chạy

Xem `mangahub/README.md` (đoạn Discussion). Live run: [live-run/live.txt](live-run/live.txt), log [live-run/backend.log](live-run/backend.log), [live-run/catalog.log](live-run/catalog.log). Client WS trong live run là một chương trình Go tạm (gorilla, `%TEMP%\mhf05\live`, ngoài repo), không phải TUI. Chương trình này chạy `catalog.exe` + `backend.exe` thật trên port 28080/29090–29092 và dừng chúng bằng CTRL_BREAK.

## 5. File thay đổi

- Mới: `internal/protocol/chat.go`, `internal/wshub/wshub.go`, `internal/wshub/wshub_test.go`, `internal/httpapi/chat_test.go`, `internal/tui/chat.go`, `internal/tui/chat_test.go`.
- Sửa: `internal/auth/auth.go` (`ParseUser`, `Username`), `internal/httpapi/router.go` (`/ws`, tham số `chat`), `cmd/backend/main.go` (tạo hub, `chat.Close()` khi shutdown), `internal/tui/app.go` (F4, trang `chat`, `wsURL`, `wsState`, `chatOut`, help, footer, status bar), `go.mod`/`go.sum` (gorilla direct), call site `NewRouter` trong `router_test.go`, `admin_test.go`, `tui/app_test.go` (`startChatBackend`), `tui/library_review_test.go`, `tui/notify_test.go`; `README.md`.

## 6. Giới hạn đã biết

- Không lưu lịch sử chat; client chỉ thấy tin gửi lúc nó đang ở trong room.
- TUI hiện một room tại một thời điểm.
- TUI không đặt read deadline phía client: nếu mạng mất mà không có FIN/RST (half-open), TUI chỉ phát hiện khi lần ghi tiếp theo lỗi. Trên localhost, backend chết luôn tạo RST/FIN và được phát hiện ngay.
- Reconnect + tự join lại room đã có test tự động của Agent 3 (`internal/tui/chat_review_test.go`).
- Chưa chạy TUI trên terminal thật (TTY); phần TUI mới được kiểm bằng `tcell.SimulationScreen`.
