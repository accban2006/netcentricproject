// Package catalogrpc is the gRPC controller of the Manga Catalog Service:
// it validates requests, calls model/catalog and maps errors to gRPC codes.
package catalogrpc

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	"mangahub/gen/catalogpb"
	"mangahub/internal/model/catalog"
)

// maxQueryLen bounds the search text; titles are far shorter.
const maxQueryLen = 100

// Server implements the CatalogService RPCs on top of catalog.db.
type Server struct {
	catalogpb.UnimplementedCatalogServiceServer
	db *sql.DB
}

func (s *Server) SearchManga(ctx context.Context, req *catalogpb.SearchMangaRequest) (*catalogpb.SearchMangaResponse, error) {
	q := strings.TrimSpace(req.GetQuery())
	if utf8.RuneCountInString(q) > maxQueryLen {
		return nil, status.Errorf(codes.InvalidArgument, "query longer than %d characters", maxQueryLen)
	}
	manga, err := catalog.Search(ctx, s.db, q)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}
	return &catalogpb.SearchMangaResponse{Manga: manga}, nil
}

func (s *Server) GetManga(ctx context.Context, req *catalogpb.GetMangaRequest) (*catalogpb.Manga, error) {
	if req.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "manga id is required")
	}
	m, err := catalog.Get(ctx, s.db, req.GetId())
	if errors.Is(err, catalog.ErrNotFound) {
		return nil, status.Errorf(codes.NotFound, "manga %q not found", req.GetId())
	}
	if err != nil {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}
	return m, nil
}

// UpdateChapters raises total_chapters for a chapter release. A negative,
// equal or lower count is InvalidArgument: chapter counts never go back.
func (s *Server) UpdateChapters(ctx context.Context, req *catalogpb.UpdateChaptersRequest) (*catalogpb.Manga, error) {
	id, total := req.GetId(), req.GetTotalChapters()
	if id == "" {
		return nil, status.Error(codes.InvalidArgument, "manga id is required")
	}
	if total < 0 {
		return nil, status.Error(codes.InvalidArgument, "total_chapters must not be negative")
	}
	m, err := catalog.UpdateChapters(ctx, s.db, id, total)
	if err == nil {
		return m, nil
	}
	if !errors.Is(err, catalog.ErrNotIncreased) {
		return nil, status.Errorf(codes.Internal, "%v", err)
	}
	cur, err := s.GetManga(ctx, &catalogpb.GetMangaRequest{Id: id})
	if err != nil {
		return nil, err // NotFound or Internal, already a gRPC status
	}
	return nil, status.Errorf(codes.InvalidArgument, "total_chapters must be greater than the current %d", cur.GetTotalChapters())
}

// logRPC logs every catalog RPC so a demo can show the Gin -> gRPC hop.
// Health checks are skipped: the server polls them every few seconds.
func logRPC(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	start := time.Now()
	resp, err := handler(ctx, req)
	if !strings.HasPrefix(info.FullMethod, "/grpc.health.") {
		log.Printf("catalog: grpc %s -> %s (%s)", info.FullMethod, status.Code(err), time.Since(start).Round(time.Microsecond))
	}
	return resp, err
}

// NewGRPCServer returns a gRPC server exposing the catalog RPCs plus the
// standard health service the server uses for its status report.
func NewGRPCServer(db *sql.DB) *grpc.Server {
	s := grpc.NewServer(grpc.UnaryInterceptor(logRPC))
	catalogpb.RegisterCatalogServiceServer(s, &Server{db: db})
	healthpb.RegisterHealthServer(s, health.NewServer())
	return s
}
