# s6-testing — Biên bản kiểm chứng

Phạm vi và yêu cầu T-R1…T-R8: [scope.md](scope.md). Thư mục chạy: `mangahub/`. Môi trường: go1.27.1 windows/amd64, CGO bật (cần cho `-race`), Windows 11.

## 1. Ma trận bao phủ theo đề (PDF tr.7, mục 8 "Minimum test coverage")

Tên test đã được kiểm là tồn tại (`grep "func <Tên>("`, 2026-11-24).

| Giao thức | Luồng bình thường | Âm / biên |
|---|---|---|
| HTTP (Gin) | `TestRegisterLoginAndProtectedRoute`, `TestSearchManga`, `TestLibraryAddAndList` (`internal/httpapi`) | `TestAccountErrors` (401/409/400), `TestOversizedBodyRejected`, `TestProgressValidation` (chapter > total → 400), `TestUnknownRouteIsJSON404`, `TestReviewAccountInputEdges` |
| TCP (`net`) | `TestPublishGoesOnlyToOtherSessionsOfSameUser` (`internal/tcphub`), `TestProgressEventGoesToOtherSessionsOfSameUser` (`internal/httpapi`) | `TestConnWithoutAuthIsClosedAfterTimeout`, `TestBadFirstMessageIsRejected`, `TestAuthWithoutNewlineIsNotProcessed`, `TestExpiredOrForeignTokenIsRejected`, `TestReviewOverlongLineBeforeAuthIsClosed`, `TestStuckClientDoesNotBlockPublish` |
| UDP (`net`) | `TestTwoSubscribersReceiveAndUnsubscribedDoesNot`, `TestUnsubscribeStopsAlerts` (`internal/udpnotify`), `TestReleaseUpdatesCatalogThenNotifiesSubscribers` (`internal/httpapi`) | `TestSubscribeNeedsValidToken`, `TestBadDatagramsAreIgnored`, `TestDeadReceiverDoesNotStopOthers`, `TestOversizedNewChapterIsNotSent`, `TestReviewServeSurvivesOversizedDatagram` |
| WebSocket (Gorilla) | `TestChatReachesOnlyRoomMembers` (`internal/wshub`), `TestWSChatThroughRouter` (`internal/httpapi`) | `TestWSUpgradeNeedsValidJWT` (401, không upgrade), `TestMembershipIsCheckedByServer`, `TestDisconnectedClientIsRemoved`, `TestUnresponsiveClientIsDroppedByPingPong`, `TestOversizedFrameClosesOnlyThatClient` |
| gRPC | `TestSearchMangaOverGRPC`, `TestGetMangaOverGRPC`, `TestUpdateChaptersOverGRPC` (`internal/catalog`) | `TestGetMangaOverGRPC` (NotFound/InvalidArgument), `TestUpdateChaptersOverGRPC` (giảm/âm → InvalidArgument), `TestMangaCatalogDownIs503` (tắt + treo → 503 có giới hạn), `TestReviewCatalogStallsMidCallAndCodeMapping` |

| Yêu cầu đề | Test |
|---|---|
| T-R2 "one concurrent two-client test" | `TestConcurrentRegisterSameUsername`, `TestReviewConcurrentClients` (HTTP); `TestReviewConcurrentProgressUpdatesSameRow` (20 PUT); `TestReviewConcurrentPublishManyUsersAndSessions` (TCP); `TestConcurrentSubscribersAndBroadcasts` (UDP); `TestConcurrentClients` (WS); `TestReviewConcurrentRPCs` (gRPC); TUI thật: `TestProgressSyncBetweenTwoTUIs`, `TestChatBetweenTUIs` |
| T-R3 "one restart/persistence test" | `TestLibrarySurvivesRestart`, `TestLoginWorksAfterRestart` (backend), `TestDataSurvivesReopen` (store), `TestMangaSurvivesReopen` (catalog), `TestReviewBackendRecoversAfterCatalogRestart`, `TestReviewTUIResubscribesAfterBackendRestart` |
| T-R4 "one unauthorized-user test" | `TestProtectedRouteRejectsBadTokens` (không token / token giả → 401), `TestLibraryIsolatedPerUser` (A không thấy library của B), `TestReleaseAuthorization` (admin), `TestReviewSessionHeaderOfAnotherUser`, `TestWSUpgradeNeedsValidJWT`, `TestSubscribeNeedsValidToken`, `TestExpiredOrForeignTokenIsRejected` |

## 2. "Example verification record" và "Sample live challenges" (PDF tr.7)

| Dòng trong đề | Test tự động | Ghi chú |
|---|---|---|
| Progress/TCP: 2 session cùng user, A cập nhật chapter 12, B hiện không cần refresh | `TestProgressSyncBetweenTwoTUIs` (2 TUI thật), `TestProgressEventGoesToOtherSessionsOfSameUser` | |
| Chat/WS: A/B room 1, C room 2; C không nhận | `TestChatReachesOnlyRoomMembers`, `TestChatBetweenTUIs` (3 TUI) | |
| Catalog/gRPC: tắt catalog, search lại; TUI báo lỗi có giới hạn | `TestBrowseFlow` (`internal/tui/browse_test.go:136`: `stopCatalog()` rồi search, chờ `Search failed: Catalog service unavailable`, ≤ 2 s) | |
| Challenge: progress > total_chapters | `TestProgressValidation` | |
| Challenge: thiếu newline TCP | `TestAuthWithoutNewlineIsNotProcessed`, `TestReadTCPLineFraming` | |
| Challenge: UDP chưa đăng ký không nhận | `TestTwoSubscribersReceiveAndUnsubscribedDoesNot` | |
| Challenge: gỡ WS client đã disconnect | `TestDisconnectedClientIsRemoved`, `TestReviewNoPumpLeftAfterDisconnect` | |
| Challenge: gRPC timeout có giới hạn | `TestMangaCatalogDownIs503`, `TestHealthCatalogUnavailableIsBounded` | |
| Challenge: cache Redis | Không áp dụng | F07 ngoài phạm vi |

## 3. Chạy `-race` toàn bộ package (T-R2, T-R5)

Log: [logs/stability-race.txt](logs/stability-race.txt), ghi xong 2026-11-24 13:57 (+07). File `.go` sửa gần nhất lúc 09:48 cùng ngày (`internal/store/store.go`), và không có file `.go` nào mới hơn log, nên log phản ánh code hiện tại.

Log chỉ có kết quả, không có dòng lệnh. Theo nội dung (10 package `internal/*`, cuối log `exit=0`), lệnh là `go test -race` trên `./internal/...`. Không xác định được cờ `-count`, nên không ghi đây là bằng chứng chạy lặp.

| Package | Kết quả | Thời gian |
|---|---|---|
| `internal/auth` | ok | 18.702s |
| `internal/catalog` | ok | 3.065s |
| `internal/config` | ok | 1.311s |
| `internal/protocol` | ok | 1.294s |
| `internal/store` | ok | 2.501s |
| `internal/tcphub` | ok | 39.775s |
| `internal/udpnotify` | ok | 28.093s |
| `internal/wshub` | ok | 17.293s |
| `internal/httpapi` | ok | 226.494s |
| `internal/tui` | ok | 375.330s |

Kết quả: **PASS**. 10/10 package ok, không có `DATA RACE`, exit 0. Các test hai client đồng thời ở §1 (T-R2) đều nằm trong các package trên.

## 4. Chưa có bằng chứng trong biên bản này

| Mục | Trạng thái | Lý do |
|---|---|---|
| T-R5: `go test ./...` (không `-race`) trên code hiện tại | NOT RUN | §3 chỉ có `-race`. `gofmt -l` và `go vet ./...` sạch trên code hiện tại theo `docs/s4-data/verification.md`, nhưng chưa chạy lại trong biên bản này |
| Chạy lặp phát hiện test flaky (scope) | Một phần (2026-11-25) | §5: chỉ chạy lặp `TestReviewCatalogStallsMidCallAndCodeMapping` (`-count=30`, cả thường lẫn `-race`, 60/60 PASS). Toàn bộ suite với `-count>1` vẫn NOT RUN |
| Mutation check bằng [mutate.sh](mutate.sh) | NOT RUN | Chưa có `logs/mutation.txt` |

## 5. Chạy lại toàn bộ 2026-11-25 14:1x (+07): kiểm tiêu chí A-

Thư mục `mangahub/`, go1.27.1 windows/amd64, CGO=1. Log: [logs/a-minus-2026-11-25.txt](logs/a-minus-2026-11-25.txt).

| Lệnh | Kết quả |
|---|---|
| `gofmt -l .` | sạch (không in file nào) |
| `go vet ./...` | PASS |
| `go test -race -count=1 -v ./...` | **FAIL**: 161 PASS, 1 FAIL, 0 `DATA RACE`; 11/12 package ok, `internal/httpapi` FAIL |
| `go test -count=30 -run 'TestReviewCatalogStallsMidCallAndCodeMapping$' ./internal/httpapi` | PASS 30/30 |
| như trên, thêm `-race` | PASS 30/30 |

Lỗi (flaky, chỉ thấy khi chạy cả bộ, máy tải nặng):

| Mức độ | Req | file:dòng | Tái hiện | Expected | Actual | Đề xuất |
|---|---|---|---|---|---|---|
| Trung bình | F06-6 / X12 | `internal/httpapi/manga_review_test.go:78`; nguồn gốc ở `internal/catalogclient/client.go` (`Search`/`Get`/`UpdateChapters`) | Chạy `go test -race ./...` cả bộ; catalog giả `slow` trả `codes.Internal` đúng lúc deadline (server và client cùng hết hạn) | `/api/manga/slow` → 503 sau ~timeout | 500 `{"error":"internal server error"}` sau 300 ms | Phía client: nếu `err != nil` và `ctx.Err() != nil` thì coi là `DeadlineExceeded` → 503. Catalog thật cũng có thể gặp: `catalog.go:140,166` gói lỗi SQL (kể cả ctx hết hạn) thành `codes.Internal`. CHƯA SỬA |
