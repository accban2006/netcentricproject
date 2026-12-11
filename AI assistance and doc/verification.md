# Verification — f02-discovery (Agent 3: Review & Test)

Ngày: 2026-11-23. Nguồn yêu cầu: `IT096IIU_MangaHub_Project_Student (1).pdf`, trang PDF 2–3 mục "F02 -- Manga discovery and details (HTTP → gRPC)"; trang PDF 3 mục "F06 -- Catalog service boundary (gRPC)"; trang PDF 4 bảng "Required HTTP endpoints" và câu "400 invalid input … 404 unknown manga … 503 unavailable catalog", đoạn "gRPC: … The Gin-to-gRPC path requires deadlines"; trang PDF 4–5 mục 5 "Minimum dataset" + bảng `manga`. Quy tắc: `netcentricproject/CLAUDE.md` §2, §3, §4 F02/F06, §6, §8, §9.

Đầu vào Agent 2 (`scope.md`, `implementation.md`, `live-run/*.log`) chỉ dùng làm tham chiếu; mọi kết luận dưới đây dựa trên lệnh chạy lại trong phiên này.

## 1. Môi trường

| Mục | Giá trị |
|---|---|
| Thư mục chạy | `D:\appdata\netcentricstuff\netcentricproject\mangahub` (không phải Git repo) |
| OS / shell | Windows 11 Home 10.0.26200, Git Bash |
| Go | `go1.27.1 windows/amd64`, `CGO_ENABLED=1` (race detector chạy được) |
| Stub gRPC | header: `protoc-gen-go v1.34.2`, `protoc-gen-go-grpc v1.4.0`, `protoc v5.27.3` |
| Live run | binary build vào `%TEMP%\mhf02review`; port `HTTP 127.0.0.1:28080`, `TCP 29090`, `UDP 29091`, `gRPC 29092`; DB trong thư mục tạm |

## 2. Lệnh tĩnh và test

| Lệnh | Kết quả thật | Trạng thái |
|---|---|---|
| `gofmt -l .` (trước và sau khi thêm review test) | không in gì | PASS |
| `go vet ./...` | exit 0 | PASS |
| `go mod tidy -diff` | diff rỗng | PASS |
| `go list -deps ./cmd/tui \| grep -E "grpc\|catalogpb\|internal/catalog"` | không có dòng nào (grep exit 1) | PASS — TUI không phụ thuộc gRPC |
| `go list -deps ./cmd/backend \| grep "mangahub/internal/catalog$"` | không có dòng nào | PASS — backend không import package catalog server |
| grep `CatalogDB`/`catalog.db` ngoài test | chỉ `cmd/catalog/main.go`, `internal/catalog`, `internal/config` | PASS — backend không mở `catalog.db` |
| `go test -count=1 ./...` (baseline, chưa có review test) | 8 package `ok` | PASS |
| `go test -race -count=1 ./...` (baseline) | 8 package `ok` (httpapi 34.9 s, tui 17.9 s) | PASS |
| `go test -race -count=1 ./...` (có review test) | `catalog` ok; `httpapi` **FAIL** (`TestReviewMangaInputEdges`); `tui` **FAIL** (`TestReviewStaleDetailsReplyKeepsNewerMessage`); các package khác ok; **không có `WARNING: DATA RACE`** | FAIL (2 lỗi thật, xem DEF-01, DEF-02) |

### Review test đã thêm (file mới, không sửa implementation hay test của Agent 2)

| File | Test | Kiểm tra | Kết quả |
|---|---|---|---|
| `mangahub/internal/catalog/catalog_review_test.go` | `TestReviewBrokenSeedLeavesCatalogEmpty` | seed JSON cắt cụt / trùng `id` / `total_chapters` âm → `Seed` trả lỗi và bảng vẫn 0 dòng (không import một phần) | PASS |
| | `TestReviewSearchHostileAndBoundaryQueries` | qua gRPC thật: `'; DROP TABLE manga;--`, `" OR 1=1 --`, `_`, `\`, `進撃の巨人`, emoji → 0 kết quả, không lỗi; đúng 100 ký tự → OK; bảng còn ≥30 dòng sau đó; `GetManga` với `' OR '1'='1`, `one-piece/../naruto`, `ONE-PIECE`, ` one-piece` → `NotFound` | PASS |
| | `TestReviewConcurrentRPCs` | 32 RPC Search/Get song song trên một kết nối SQLite, chạy dưới `-race` | PASS |
| `mangahub/internal/httpapi/manga_review_test.go` | `TestReviewCatalogStallsMidCallAndCodeMapping` | catalog giả **đã kết nối** nhưng handler treo (khác test "hung" của Agent 2 vốn treo ở bước handshake) → 503 `Catalog service unavailable` trong khoảng [timeout, timeout+500 ms]; `Internal` → 500 `internal server error` (không lộ chi tiết lỗi gRPC); `InvalidArgument` → 400 | PASS |
| | `TestReviewMangaInputEdges` | `q` có `% & + ' " <script> 進撃`, chỉ khoảng trắng, `q` lặp lại (dùng giá trị đầu), 100 ký tự → 200; id `a%2Fb`, unicode, SQL, 2000 ký tự, `one-piece%20` → 404 JSON; **`q=%FF`, `q=%C3%28`, `/api/manga/%FF` (UTF-8 không hợp lệ)** | **FAIL** — 500 thay vì 400 (DEF-01); các case khác PASS |
| | `TestReviewConcurrentClients` | 2 HTTP client × 40 request Search/Get đồng thời qua một backend + một kết nối gRPC; mỗi phản hồi đúng manga yêu cầu; `-race` | PASS |
| | `TestReviewBackendRecoversAfterCatalogRestart` | catalog dừng → 503; khởi động lại cùng địa chỉ → backend tự phục hồi về 200 (log: `recovered 1.009s`) | PASS |
| `mangahub/internal/tui/browse_review_test.go` | `TestReviewSupersededSearchIsDropped` | tview thật trên `SimulationScreen`, backend giả: search chậm (800 ms) rồi search nhanh → UI đọc được ngay (`Searching...`, không chặn event loop); kết quả trễ của search cũ không đè kết quả mới | PASS |
| | `TestReviewStaleDetailsReplyKeepsNewerMessage` | `loadDetails` chậm đang chạy, rồi search mới lỗi 503 → `Search failed: Catalog service unavailable`; sau khi phản hồi details cũ về, thông báo phải còn | **FAIL** — thông báo bị xóa thành `""` (DEF-02) |

Lệnh tái hiện riêng: `go test -count=1 -run Review -v ./internal/catalog/ ./internal/httpapi/ ./internal/tui/`.

## 3. Chạy thật (catalog + backend)

Lệnh: `go build -o %TEMP%\mhf02review\catalog.exe ./cmd/catalog`, tương tự `./cmd/backend`. Env: `GRPC_ADDR=CATALOG_ADDR=127.0.0.1:29092 HTTP_ADDR=127.0.0.1:28080 TCP_ADDR=127.0.0.1:29090 UDP_ADDR=127.0.0.1:29091 CATALOG_DB/BACKEND_DB=%TEMP%\mhf02review\*.db CATALOG_SEED=<đường dẫn tuyệt đối data/manga_seed.json> JWT_SECRET=<24+ ký tự> GIN_MODE=release` (mặc định `CATALOG_TIMEOUT=2s`). Gọi bằng `curl -w "%{http_code} %{time_total}"`.

| # | Bước | Expected | Actual | Trạng thái |
|---|---|---|---|---|
| L1 | Khởi động catalog lần 1 (DB trống) | seed ≥30 | log `catalog: imported 32 manga from …manga_seed.json` | PASS |
| L2 | `GET /api/health` | 200, catalog up | `{"catalog":"up","status":"ok"}` 200 | PASS |
| L3 | `GET /api/manga?q=one%20piece` | 200, One Piece | 200, 1 item đủ 7 trường (`id,title,author,genres,status,total_chapters,description`) | PASS |
| L4 | `GET /api/manga?q=DEATH` | không phân biệt hoa thường | 200, `death-note` | PASS |
| L5 | `GET /api/manga?q=zzzz` | 200 + rỗng | `{"items":[]}` 200 | PASS |
| L6 | `GET /api/manga` | toàn bộ catalog | 32 items, 12 thể loại | PASS |
| L7 | `GET /api/manga/frieren` | 200 đủ trường | 200, đủ 7 trường | PASS |
| L8 | `GET /api/manga/no-such-id` | 404 JSON | `{"error":"manga not found"}` 404 | PASS |
| L9 | `q` 101 ký tự | 400 JSON | `{"error":"invalid search query or manga id"}` 400; catalog log `SearchManga -> InvalidArgument` | PASS |
| L10 | `GET /api/manga?q=%FF` | 400 | **500** `{"error":"internal server error"}`; backend log `code = Internal desc = grpc: error while marshaling: string field contains invalid UTF-8`; catalog không nhận RPC nào | FAIL (DEF-01) |
| L11 | `GET /api/manga/a%2Fb` | 404 JSON | `{"error":"not found"}` 404 (NoRoute) | PASS |
| L12 | Catalog log cho L3–L9 | mỗi request HTTP có một RPC | `SearchManga -> OK` ×4, `GetManga -> OK`, `GetManga -> NotFound`, `SearchManga -> InvalidArgument` | PASS (bằng chứng F02-4) |
| L13 | Kill catalog (`kill` = TerminateProcess), `GET /api/manga?q=one` | 503, nhanh | `{"error":"Catalog service unavailable"}` 503, 0.0017 s | PASS |
| L14 | `GET /api/manga/one-piece` khi catalog tắt | 503 | 503, 0.0012 s | PASS |
| L15 | `GET /api/health` khi catalog tắt | 200, catalog unavailable | `{"catalog":"unavailable","status":"ok"}` | PASS |
| L16 | Khởi động catalog lần 2 cùng DB, poll `GET /api/manga/one-piece` | backend tự phục hồi, không seed lại | 200 sau **0.83 s**; `catalog2.log` **không** có dòng `imported` | PASS |
| L17 | Thay catalog bằng listener "treo" (Python nhận TCP, không bao giờ trả lời) trên 29092, `GET /api/manga?q=one` | 503 sau ~deadline 2 s, không treo | 503 sau **2.002 s**; log `code = DeadlineExceeded` | PASS |
| L18 | Ngay sau đó `GET /api/manga/one-piece`, `/api/health` | bị chặn thời gian | 503 trong 0.0013 s (kênh gRPC ở TRANSIENT_FAILURE, fail-fast `Unavailable`); health 200 `unavailable` | PASS |

Dừng process: `kill` (TerminateProcess) cho catalog, listener giả và backend. Sau đó `tasklist` không còn `catalog.exe`/`backend.exe`, `netstat -ano` không còn LISTEN trên 28080/29090–29092.

## 4. Đối chiếu yêu cầu

| ID | PDF | Code | Bằng chứng | Kết luận |
|---|---|---|---|---|
| F02-1 Danh sách tìm kiếm, chọn bằng phím | tr.2 F02 ý 1; tr.3–4 "Required TUI screens" | `internal/tui/browse.go:25-70` (InputField + List, Tab// chuyển focus, Up/Down), `app.go:102` F2 | `TestBrowseFlow` (SimulationScreen + Gin + gRPC thật: ≥30 dòng sau đăng nhập, search `death` → 1 dòng); `TestReviewSupersededSearchIsDropped` (event loop không bị chặn, kết quả cũ bị bỏ). Review code: mọi gọi HTTP trong goroutine, widget chỉ đổi trong `QueueUpdateDraw` (`browse.go:84-110,116-133`, `app.go:177,210`). TTY thật: NOT RUN | PASS (tự động); demo TTY: NOT RUN |
| F02-2 Panel chi tiết | tr.2 F02 ý 1; tr.5 bảng `manga` | `browse.go:72-76` `detailsText` (title, author, genres, status, chapters, description; có `tview.Escape`) | `TestBrowseFlow` kiểm 6 giá trị trong panel; L3/L7 đủ 7 trường JSON | PASS |
| F02-3 Không có kết quả | tr.2 F02 "search with no results"; CLAUDE.md §4 F02 | `httpapi/manga.go:37` slice khởi tạo rỗng; `browse.go:99-101` | `TestSearchManga` (`{"items":[]}`), `TestBrowseFlow` (`No results for "zzzz".`), L5 | PASS |
| F02-4 Đi qua gRPC, không đọc catalog DB | tr.2 F02 ý 2; tr.3 F06 ý 3 | `catalogclient.Search/Get`; `catalog.logRPC` | `go list -deps` (mục 2); L12 catalog log mỗi request; review test đều đi qua gRPC thật | PASS |
| F02-5 Catalog tắt → lỗi có giới hạn | tr.2–3 F02 "stop gRPC and explain"; tr.3 F06 "controlled HTTP error instead of a hang" | `catalogclient.HTTPStatus`, `httpapi.catalogError`, `browse.go:95-97` | `TestMangaCatalogDownIs503` (stopped + hung handshake), `TestReviewCatalogStallsMidCallAndCodeMapping` (treo giữa RPC), `TestBrowseFlow` (TUI < 2 s), L13–L18 (0.0017 s / 2.002 s) | PASS — kèm DEF-02 (thông báo lỗi có thể bị xóa trong một thứ tự sự kiện cụ thể) |
| F06-3 Seed ≥30, ≥4 thể loại, chỉ khi rỗng | tr.4 mục 5 | `catalog.Seed` (`catalog.go:67-100`, một transaction) | 32 manga / 12 thể loại (L6 + script đếm file: 32 id duy nhất, không thể loại chứa dấu phẩy); `TestSeedOnlyWhenEmpty`; L16 không seed lại; `TestReviewBrokenSeedLeavesCatalogEmpty` | PASS |
| F06-4 Status gRPC | tr.3 F06 ý 3 | `catalog.go:127-164` | `TestGetMangaOverGRPC` (NotFound, InvalidArgument id rỗng), `TestSearchMangaOverGRPC` (InvalidArgument query dài), L9/L12. `UpdateChapters` (update sai → InvalidArgument) ngoài phạm vi F02, hiện `Unimplemented` | PASS cho Search/Get; UpdateChapters: NOT RUN (F04) |
| F06-5 Client deadline mỗi lời gọi | tr.3 F06; tr.4 "requires deadlines" | `catalogclient/client.go:51,69,80` — `context.WithTimeout` trong `Healthy`, `Search`, `Get`; handler chỉ gọi 2 hàm này (`manga.go:32,47`) | hung handshake (Agent 2), treo giữa RPC (review), L17 2.002 s với deadline 2 s | PASS |
| F06-6 Ánh xạ lỗi → HTTP | tr.4 status; CLAUDE.md §4 F06 | `client.go:90-101` | NotFound→404 (L8), InvalidArgument→400 (L9 + review fake), Unavailable→503 (L13), DeadlineExceeded→503 (L17), Internal→500 không lộ chi tiết (review) | PASS cho bảng ánh xạ; xem DEF-01 (input không hợp lệ bị thành `Internal` → 500) |
| N06 Struct dùng chung | CLAUDE.md §5 | `internal/protocol/manga.go` dùng ở `httpapi/manga.go` và `tui/api.go` | grep import; TUI không import `catalogpb` | PASS |
| X01 HTTP: search (phần F02) | — | — | L3–L6, `TestSearchManga` | PASS (register/login đã PASS ở F01) |
| X11 GetManga id thật / id sai | — | — | L7 200, L8 404; `TestGetManga` | PASS |
| X12 Catalog tắt → 503 trước deadline | — | — | L13–L18; `TestMangaCatalogDownIs503`; review stall | PASS |
| Kiến trúc §2 | tr.1 System overview; tr.2 "TUI client does not need to connect to the catalog gRPC server" | — | mục 2 (`go list -deps`, grep `catalog.db`) | PASS |

## 5. Lỗi phát hiện

| ID | Mức độ | Requirement | file:dòng | Cách tái hiện | Expected | Actual | Đề xuất |
|---|---|---|---|---|---|---|---|
| DEF-01 | minor (sai status cho input không hợp lệ; không chặn demo) | F02, F06-6, PDF tr.4 "400 invalid input" | `internal/httpapi/manga.go:32` (`c.Query("q")`), `:47` (`c.Param("id")`) | `curl "http://127.0.0.1:8080/api/manga?q=%FF"` hoặc `/api/manga/%FF`; test `TestReviewMangaInputEdges` | 400 JSON (input sai) | 500 `{"error":"internal server error"}`. Nguyên nhân: field `string` của proto3 bắt buộc UTF-8 hợp lệ; gRPC client marshal thất bại trước khi gửi → `codes.Internal` → 500. Catalog không nhận RPC | Trong hai handler, kiểm `utf8.ValidString(...)` trước khi gọi catalog; không hợp lệ → `400 {"error":"invalid search query or manga id"}` (cùng thông điệp với `catalogError` cho 400). Sau khi sửa, `TestReviewMangaInputEdges` phải PASS |
| DEF-02 | minor (UI: mất phản hồi lỗi nhìn thấy được, CLAUDE.md §8) | F02-5, §8 "mọi hành động đều có phản hồi" | `internal/tui/browse.go:121-125` | Chọn một dòng, Enter (đang `Loading details...`), rồi search mới trả lỗi trước khi details về; test `TestReviewStaleDetailsReplyKeepsNewerMessage` | Thông báo `Search failed: Catalog service unavailable` (hoặc `Searching...`, `N result(s)`, `No results…`) của search mới được giữ | Phản hồi details cũ thấy dòng đã đổi (`cur >= len(b.results)` khi danh sách rỗng) và gọi `b.msg.SetText("")` → xóa thông báo của search mới; màn hình còn danh sách trống, không có lời giải thích | Trong `loadDetails` lưu `seq := b.searchSeq`; trong callback, nếu `seq != b.searchSeq` thì `return` mà không đụng `msg`; chỉ xóa `msg` khi vẫn cùng lượt search nhưng người dùng đã chuyển dòng |

Không phát hiện: data race (mọi lần `-race`); SQL nối chuỗi (`catalog.go:89-91,133,156` đều dùng `?`); SQL injection/wildcard qua `q` hoặc `id`; response lỗi không phải JSON; rò chi tiết lỗi gRPC ra client; goroutine ghi widget trực tiếp; gọi mạng trên UI goroutine; treo khi catalog tắt, treo handshake hoặc treo giữa RPC.

### Nhận xét phi chặn (nit)

| ID | file:dòng | Nhận xét | Đề xuất |
|---|---|---|---|
| NIT-01 | `docs/f02-discovery/implementation.md` (dòng F06-3) | Ghi "11 thể loại"; file seed thực tế có **12** (`action, adventure, comedy, drama, fantasy, horror, mystery, romance, sci-fi, slice-of-life, sports, supernatural`) | Sửa số trong tài liệu/báo cáo |
| NIT-02 | `internal/catalog/catalog.go:129-130` | `len(q)` đếm byte nhưng thông điệp nói "characters": 34 ký tự CJK (102 byte) bị từ chối | Đếm `utf8.RuneCountInString` hoặc đổi chữ thành "bytes" |
| NIT-03 | `internal/tui/app.go:19` | `httpTimeout = 3s` cố định trong khi `CATALOG_TIMEOUT` cấu hình được; nếu đặt `CATALOG_TIMEOUT ≥ 3s`, TUI hiện `backend timed out` thay vì `Catalog service unavailable` khi catalog treo | Ghi ràng buộc trong README hoặc giữ `CATALOG_TIMEOUT` < 3 s |
| NIT-04 | `internal/catalog/catalog.go:88-95` | Seed không kiểm `id`/`title` rỗng, `status` tự do, thể loại chứa `,` sẽ bị tách sai khi đọc lại. File hiện tại sạch (đã kiểm bằng script) | Tùy chọn: kiểm tối thiểu `id != "" && title != ""` khi seed |
| NIT-05 | `internal/catalog/catalog.go:125-133` | `lower()` của SQLite chỉ xử lý ASCII — Agent 2 đã ghi là giới hạn; mọi title trong seed là ASCII nên không ảnh hưởng demo | Giữ trong "Known limitations" |
| NIT-06 | `internal/httpapi/manga.go:59` | log in `c.Request.URL.Path` đã decode (có thể chứa byte không hợp lệ do client gửi) | Dùng `%q` cho path trong log |

## 6. NOT RUN

- TUI tương tác với TTY thật (gõ phím người dùng, nhìn bố cục): NOT RUN — agent không có terminal tương tác. Thay thế: `TestBrowseFlow` và hai review test TUI chạy app tview thật trên `tcell.SimulationScreen`. Cần người dùng demo theo thứ tự catalog → backend → TUI.
- Ctrl+C/graceful shutdown của catalog và backend trong live run: NOT RUN — process được dừng bằng `kill` (TerminateProcess); graceful stop của backend đã kiểm ở F01, của catalog chưa kiểm ở phiên này.
- `UpdateChapters` (InvalidArgument khi chapter âm/giảm): NOT RUN — thuộc F04, hiện `Unimplemented`.
- Mutation testing: NOT RUN — không sửa tạm code implementation trong phiên này.

## 7. Dọn dẹp

- Đã xóa `%TEMP%\mhf02review` (binary, `catalog.db`, `backend.db`, log, `hang.py`) và `/tmp/mhb.txt`.
- `tasklist` không còn `catalog.exe`/`backend.exe`; `netstat -ano` không còn LISTEN trên 28080/29090/29091/29092.
- `find mangahub -name "*.db*" -o -name "*.exe"` → rỗng.
- File để lại có chủ đích: ba file review test ở mục 2. Hai test FAIL (`TestReviewMangaInputEdges`, `TestReviewStaleDetailsReplyKeepsNewerMessage`) phản ánh DEF-01/DEF-02 và sẽ xanh khi lỗi được sửa; không chỉnh test cho xanh.

## 8. Sửa lỗi và kiểm tra lại (Agent chính, vai Agent 2; 2026-11-23)

Agent 3 không chạy lại phần này. Kết quả dưới đây là các lệnh agent chính chạy trên code đã sửa, dùng nguyên test review của Agent 3 (không sửa test).

| Lỗi | Sửa | Kiểm tra lại |
|---|---|---|
| DEF-01: `q`/`id` không phải UTF-8 hợp lệ → 500 | `internal/httpapi/manga.go` `validText`: kiểm `utf8.ValidString` trước khi gọi gRPC → 400 `{"error":"invalid search query or manga id"}` | `go test -count=1 -v -run TestReviewMangaInputEdges ./internal/httpapi` → PASS |
| DEF-02: reply details trễ xóa thông báo của search mới | `internal/tui/browse.go` `loadDetails`: lưu `seq := b.searchSeq`; callback bỏ qua (không đụng `msg`) khi đã có search mới | `go test -count=1 -v -run TestReviewStaleDetailsReplyKeepsNewerMessage ./internal/tui` → PASS |
| Nit: `maxQueryLen` đếm byte nhưng thông điệp nói "characters" | `internal/catalog/catalog.go`: đếm bằng `utf8.RuneCountInString` | có trong `go test ./internal/catalog` → PASS |
| Nit: `implementation.md` ghi 11 thể loại | sửa thành 12 (đếm lại từ `data/manga_seed.json`: 32 manga, 12 thể loại) | — |

Hồi quy (thư mục `mangahub/`, go1.27.1, CGO=1): `gofmt -l .` → rỗng; `go vet ./...` → sạch; `go test -count=1 ./...` → 8 package ok; `go test -race -count=1 ./...` → 8 package ok, không có `DATA RACE`.

Chưa sửa (nit, ghi nhận): TUI `httpTimeout` cố định 3 s (> `CATALOG_TIMEOUT` mặc định 2 s nên 503 vẫn tới trước); seed không kiểm id/title rỗng (file seed do repo kiểm soát); `lower()` chỉ ASCII (đã ghi ở README); log path chưa quote.

## 9. Chạy lại 2026-11-25 (Agent chính): flaky trên đường catalog treo

`go test -race -count=1 -v ./...` (cả bộ, máy tải nặng): `TestReviewCatalogStallsMidCallAndCodeMapping` **FAIL** 1 lần. `/api/manga/slow` trả 500 `{"error":"internal server error"}` sau 300 ms, kỳ vọng là 503. Chạy riêng `-count=30` cả thường lẫn `-race` thì 60/60 PASS. Nguyên nhân: gRPC truyền deadline của client sang server, catalog giả trả `codes.Internal` khi ctx của nó hết hạn, và reply đó có thể tới trước timer của client. Catalog thật cũng gói lỗi ctx thành `codes.Internal` (`catalog.go:140,166`), nên có thể gặp cùng tình huống (suy luận, chưa tái hiện). Vì vậy dòng F02-5 / F06-6 ở §4 không còn PASS tuyệt đối với trường hợp "treo giữa RPC". Trạng thái: CHƯA SỬA. Chi tiết và đề xuất sửa ở `docs/s6-testing/verification.md` §5; log `docs/s6-testing/logs/a-minus-2026-11-25.txt`.
