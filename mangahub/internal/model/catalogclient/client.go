// Package catalogclient is the server's gRPC client for the catalog service.
package catalogclient

import (
	"context"
	"errors"
	"fmt"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	"mangahub/gen/catalogpb"
	"mangahub/internal/model/protocol"
)

// Errors a catalog call can wrap; callers map them to their own status codes.
// Any other error is an unexpected catalog fault.
var (
	ErrNotFound    = errors.New("manga not found")
	ErrInvalid     = errors.New("invalid catalog request")
	ErrUnavailable = errors.New("catalog service unavailable")
)

// callError wraps a gRPC error in the matching sentinel, keeping the gRPC
// detail in the message for logs.
func callError(op string, err error) error {
	switch status.Code(err) {
	case codes.NotFound:
		return fmt.Errorf("%s: %w: %w", op, ErrNotFound, err)
	case codes.InvalidArgument:
		return fmt.Errorf("%s: %w: %w", op, ErrInvalid, err)
	case codes.Unavailable, codes.DeadlineExceeded:
		return fmt.Errorf("%s: %w: %w", op, ErrUnavailable, err)
	default:
		return fmt.Errorf("%s: %w", op, err)
	}
}

func toManga(m *catalogpb.Manga) protocol.Manga {
	genres := m.GetGenres()
	if genres == nil {
		genres = []string{}
	}
	return protocol.Manga{
		ID:            m.GetId(),
		Title:         m.GetTitle(),
		Author:        m.GetAuthor(),
		Genres:        genres,
		Status:        m.GetStatus(),
		TotalChapters: int(m.GetTotalChapters()),
		Description:   m.GetDescription(),
	}
}

type Client struct {
	conn    *grpc.ClientConn
	health  healthpb.HealthClient
	catalog catalogpb.CatalogServiceClient
	timeout time.Duration
}

// New prepares a connection to addr. It does not dial yet, so the server can
// start before the catalog; every call is bounded by timeout.
func New(addr string, timeout time.Duration) (*Client, error) {
	// Cap reconnect backoff (default max is 120s) so a restarted catalog is
	// picked up within seconds during a demo.
	params := grpc.ConnectParams{Backoff: backoff.DefaultConfig, MinConnectTimeout: timeout}
	params.Backoff.MaxDelay = 3 * time.Second
	conn, err := grpc.NewClient(addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithConnectParams(params),
		grpc.WithUnaryInterceptor(deadlineWins))
	if err != nil {
		return nil, fmt.Errorf("catalog client for %q: %w", addr, err)
	}
	return &Client{
		conn:    conn,
		health:  healthpb.NewHealthClient(conn),
		catalog: catalogpb.NewCatalogServiceClient(conn),
		timeout: timeout,
	}, nil
}

// deadlineWins reports a call whose own deadline has passed as DeadlineExceeded.
// The catalog sees the same propagated deadline and may answer first with the
// error of its interrupted query (Internal), which would otherwise become 500.
func deadlineWins(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	err := invoker(ctx, method, req, reply, cc, opts...)
	if err != nil && ctx.Err() != nil {
		return status.FromContextError(ctx.Err()).Err()
	}
	return err
}

// Healthy returns nil when the catalog answers the standard gRPC health check
// with SERVING before the deadline.
func (c *Client) Healthy(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	resp, err := c.health.Check(ctx, &healthpb.HealthCheckRequest{})
	if err != nil {
		return fmt.Errorf("catalog health check: %w", err)
	}
	if resp.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		return fmt.Errorf("catalog health check: status %s", resp.GetStatus())
	}
	return nil
}

func (c *Client) Close() error {
	return c.conn.Close()
}

// Search calls SearchManga; the call is bounded by the client timeout.
func (c *Client) Search(ctx context.Context, query string) ([]protocol.Manga, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	resp, err := c.catalog.SearchManga(ctx, &catalogpb.SearchMangaRequest{Query: query})
	if err != nil {
		return nil, callError("SearchManga", err)
	}
	items := make([]protocol.Manga, 0, len(resp.GetManga()))
	for _, m := range resp.GetManga() {
		items = append(items, toManga(m))
	}
	return items, nil
}

// Get calls GetManga; the call is bounded by the client timeout.
func (c *Client) Get(ctx context.Context, id string) (protocol.Manga, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	m, err := c.catalog.GetManga(ctx, &catalogpb.GetMangaRequest{Id: id})
	if err != nil {
		return protocol.Manga{}, callError("GetManga", err)
	}
	return toManga(m), nil
}

// UpdateChapters calls UpdateChapters; the call is bounded by the client timeout.
func (c *Client) UpdateChapters(ctx context.Context, id string, total int32) (protocol.Manga, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	m, err := c.catalog.UpdateChapters(ctx, &catalogpb.UpdateChaptersRequest{Id: id, TotalChapters: total})
	if err != nil {
		return protocol.Manga{}, callError("UpdateChapters", err)
	}
	return toManga(m), nil
}
