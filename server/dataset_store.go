package server

import (
	"context"
	"fmt"
	"sync"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// datasetStore is the Redis access used by the Flight dataset operations.
// Both transports use the same keys, Lua transactions and IPC layout.
type datasetStore interface {
	hash(context.Context, string) (map[string]string, error)
	hashes(context.Context, []string) ([]map[string]string, error)
	field(context.Context, string, string) (string, error)
	fields(context.Context, string, ...string) ([]any, error)
	incr(context.Context, string) (int64, error)
	del(context.Context, string) error
	expire(context.Context, string, time.Duration) error
	writePage(context.Context, string, []any) error
	listLen(context.Context, string) (int64, error)
	listRange(context.Context, string, int64, int64) ([]string, error)
	run(context.Context, datasetScript, []string, ...any) (int, error)
	scan(context.Context, string) ([]string, error)
}

type datasetScript struct {
	source string
	cached *goredis.Script
}

func newDatasetScript(source string) datasetScript {
	return datasetScript{source: source, cached: goredis.NewScript(source)}
}

type networkDatasetStore struct{ client goredis.UniversalClient }

func (c *tenantCache) acquireDatasets(ctx context.Context) (datasetStore, func(), error) {
	t, done, err := c.acquire(ctx)
	if err != nil {
		return nil, nil, err
	}
	return networkDatasetStore{client: t.rdb}, done, nil
}

func (s networkDatasetStore) hash(ctx context.Context, key string) (map[string]string, error) {
	return s.client.HGetAll(ctx, key).Result()
}

func (s networkDatasetStore) hashes(ctx context.Context, keys []string) ([]map[string]string, error) {
	cmds := make([]*goredis.MapStringStringCmd, len(keys))
	_, err := s.client.Pipelined(ctx, func(p goredis.Pipeliner) error {
		for i, key := range keys {
			cmds[i] = p.HGetAll(ctx, key)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	hashes := make([]map[string]string, len(keys))
	for i, cmd := range cmds {
		hashes[i] = cmd.Val()
	}
	return hashes, nil
}

func (s networkDatasetStore) field(ctx context.Context, key, field string) (string, error) {
	return s.client.HGet(ctx, key, field).Result()
}

func (s networkDatasetStore) fields(ctx context.Context, key string, fields ...string) ([]any, error) {
	return s.client.HMGet(ctx, key, fields...).Result()
}

func (s networkDatasetStore) incr(ctx context.Context, key string) (int64, error) {
	return s.client.Incr(ctx, key).Result()
}

func (s networkDatasetStore) del(ctx context.Context, key string) error {
	return s.client.Del(ctx, key).Err()
}

func (s networkDatasetStore) expire(ctx context.Context, key string, ttl time.Duration) error {
	return s.client.PExpire(ctx, key, ttl).Err()
}

func (s networkDatasetStore) writePage(ctx context.Context, key string, values []any) error {
	_, err := s.client.Pipelined(ctx, func(p goredis.Pipeliner) error {
		p.HSet(ctx, key, values...)
		p.PExpire(ctx, key, uploadTTL)
		return nil
	})
	return err
}

func (s networkDatasetStore) listLen(ctx context.Context, key string) (int64, error) {
	return s.client.LLen(ctx, key).Result()
}

func (s networkDatasetStore) listRange(ctx context.Context, key string, start, stop int64) ([]string, error) {
	return s.client.LRange(ctx, key, start, stop).Result()
}

func (s networkDatasetStore) run(ctx context.Context, script datasetScript, keys []string, args ...any) (int, error) {
	return script.cached.Run(ctx, s.client, keys, args...).Int()
}

func (s networkDatasetStore) scan(ctx context.Context, pattern string) ([]string, error) {
	var mu sync.Mutex
	var keys []string
	scan := func(ctx context.Context, c *goredis.Client) error {
		it := c.Scan(ctx, 0, pattern, 1000).Iterator()
		for it.Next(ctx) {
			mu.Lock()
			keys = append(keys, it.Val())
			mu.Unlock()
		}
		return it.Err()
	}
	switch c := s.client.(type) {
	case *goredis.ClusterClient:
		err := c.ForEachMaster(ctx, scan)
		return keys, err
	case *goredis.Client:
		err := scan(ctx, c)
		return keys, err
	default:
		return nil, fmt.Errorf("unsupported Redis client %T", s.client)
	}
}
