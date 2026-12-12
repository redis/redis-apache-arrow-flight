//go:build redisflightmodule

package server

import (
	"context"
	"net"
	"time"

	"github.com/apache/arrow-go/v18/arrow/flight"
	goredis "github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

// DatasetRedisCall executes one internal Redis command. Replies use int64
// for integers, string for bulk strings, nil for nulls and []any for arrays.
type DatasetRedisCall func(ctx context.Context, command string, args ...any) (any, error)

// DatasetHashRead reads one page of hash fields in order. A missing field
// or key returns nil for the corresponding value.
type DatasetHashRead func(ctx context.Context, key string, fields ...string) ([]any, error)

// ServeModuleDatasets runs the experimental dataset-only Flight endpoint on
// a listener provided by the Redis module. It uses DB 0 with a trusted local
// caller and bypasses the standalone server's Redis connection and SQL pools.
func ServeModuleDatasets(lis net.Listener, call DatasetRedisCall, readHash DatasetHashRead) error {
	cfg := Config{}
	cfg.setDefaults()
	m := newMetrics()
	logger := skipHealth(logMiddleware(cfg.Logger, m))
	recovery := recoverMiddleware(cfg.Logger)
	gs := grpc.NewServer(
		grpc.MaxRecvMsgSize(cfg.MaxMsgSize),
		grpc.ChainUnaryInterceptor(logger.Unary, recovery.Unary),
		grpc.ChainStreamInterceptor(logger.Stream, recovery.Stream),
	)
	store := moduleDatasetStore{call: call, readHash: readHash}
	flight.RegisterFlightServiceServer(gs, &router{ds: &datasets{
		acquire: func(context.Context) (datasetStore, func(), error) {
			return store, func() {}, nil
		},
		metrics: m, prefix: cfg.KeyPrefix, ttl: cfg.DatasetTTL, alloc: cfg.Allocator,
	}})
	healthpb.RegisterHealthServer(gs, health.NewServer())
	return gs.Serve(lis)
}

type moduleDatasetStore struct {
	call     DatasetRedisCall
	readHash DatasetHashRead
}

// The module bridge returns the reply types of the fixed Redis commands
// below. An unexpected response is caught by the Flight recovery middleware.
func (s moduleDatasetStore) hash(ctx context.Context, key string) (map[string]string, error) {
	reply, err := s.call(ctx, "HGETALL", key)
	if err != nil {
		return nil, err
	}
	pairs := reply.([]any)
	hash := make(map[string]string, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		hash[pairs[i].(string)] = pairs[i+1].(string)
	}
	return hash, nil
}

func (s moduleDatasetStore) hashes(ctx context.Context, keys []string) ([]map[string]string, error) {
	hashes := make([]map[string]string, len(keys))
	for i, key := range keys {
		hash, err := s.hash(ctx, key)
		if err != nil {
			return nil, err
		}
		hashes[i] = hash
	}
	return hashes, nil
}

func (s moduleDatasetStore) field(ctx context.Context, key, field string) (string, error) {
	reply, err := s.call(ctx, "HGET", key, field)
	if err != nil {
		return "", err
	}
	if reply == nil {
		return "", goredis.Nil
	}
	return reply.(string), nil
}

func (s moduleDatasetStore) fields(ctx context.Context, key string, fields ...string) ([]any, error) {
	return s.readHash(ctx, key, fields...)
}

func (s moduleDatasetStore) incr(ctx context.Context, key string) (int64, error) {
	reply, err := s.call(ctx, "INCR", key)
	if err != nil {
		return 0, err
	}
	return reply.(int64), nil
}

func (s moduleDatasetStore) del(ctx context.Context, key string) error {
	_, err := s.call(ctx, "DEL", key)
	return err
}

func (s moduleDatasetStore) expire(ctx context.Context, key string, ttl time.Duration) error {
	_, err := s.call(ctx, "PEXPIRE", key, ttl.Milliseconds())
	return err
}

func (s moduleDatasetStore) writePage(ctx context.Context, key string, values []any) error {
	args := make([]any, 1, 1+len(values))
	args[0] = key
	_, err := s.call(ctx, "HSET", append(args, values...)...)
	if err != nil {
		return err
	}
	// Once the page is stored, attach the expiry even on cancelled uploads.
	return s.expire(context.WithoutCancel(ctx), key, uploadTTL)
}

func (s moduleDatasetStore) listLen(ctx context.Context, key string) (int64, error) {
	reply, err := s.call(ctx, "LLEN", key)
	if err != nil {
		return 0, err
	}
	return reply.(int64), nil
}

func (s moduleDatasetStore) listRange(ctx context.Context, key string, start, stop int64) ([]string, error) {
	reply, err := s.call(ctx, "LRANGE", key, start, stop)
	if err != nil {
		return nil, err
	}
	values := reply.([]any)
	list := make([]string, len(values))
	for i, v := range values {
		list[i] = v.(string)
	}
	return list, nil
}

func (s moduleDatasetStore) run(ctx context.Context, script datasetScript, keys []string, args ...any) (int, error) {
	commandArgs := make([]any, 0, 2+len(keys)+len(args))
	commandArgs = append(commandArgs, script.source, len(keys))
	for _, key := range keys {
		commandArgs = append(commandArgs, key)
	}
	reply, err := s.call(ctx, "EVAL", append(commandArgs, args...)...)
	if err != nil {
		return 0, err
	}
	return int(reply.(int64)), nil
}

func (s moduleDatasetStore) scan(ctx context.Context, pattern string) ([]string, error) {
	var keys []string
	cursor := "0"
	for {
		reply, err := s.call(ctx, "SCAN", cursor, "MATCH", pattern, "COUNT", 1000)
		if err != nil {
			return nil, err
		}
		page := reply.([]any)
		for _, key := range page[1].([]any) {
			keys = append(keys, key.(string))
		}
		cursor = page[0].(string)
		if cursor == "0" {
			return keys, nil
		}
	}
}
