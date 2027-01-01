// Package api is how other programs on this computer control the daemon. It
// translates between the gRPC contract in api/ and the daemon's features, which
// don't know about gRPC.
package api

import (
	"context"
	"log/slog"
	"runtime/debug"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"daemon/internal/api/daemonv1"
)

// NewServer returns a server with a service for each feature.
func NewServer(s Session, f Folders, y Sync, h History, l Libraries, files Files) *grpc.Server {
	srv := grpc.NewServer(
		grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handle grpc.UnaryHandler) (resp any, err error) {
			defer contain(info.FullMethod, &err)
			return handle(ctx, req)
		}),
		grpc.StreamInterceptor(func(srv any, stream grpc.ServerStream, info *grpc.StreamServerInfo, handle grpc.StreamHandler) (err error) {
			defer contain(info.FullMethod, &err)
			return handle(srv, stream)
		}),
	)
	daemonv1.RegisterSessionServiceServer(srv, &sessionService{session: s})
	daemonv1.RegisterFolderServiceServer(srv, &folderService{folders: f})
	daemonv1.RegisterSyncServiceServer(srv, &syncService{sync: y})
	daemonv1.RegisterHistoryServiceServer(srv, &historyService{history: h})
	daemonv1.RegisterLibraryServiceServer(srv, &libraryService{libraries: l, folders: f})
	daemonv1.RegisterFileServiceServer(srv, &fileService{files: files})
	return srv
}

// contain is deferred around every call. It stops a panic from taking the daemon
// down, and logs unexpected errors instead of showing them to the caller.
// Services return a status error for anything the caller should know.
func contain(method string, err *error) {
	if p := recover(); p != nil {
		slog.Error("panic", "method", method, "panic", p, "stack", string(debug.Stack()))
		*err = status.Error(codes.Internal, "internal error")
		return
	}
	if _, ok := status.FromError(*err); !ok {
		slog.Error("call failed", "method", method, "err", *err)
		*err = status.Error(codes.Internal, "internal error")
	}
}
