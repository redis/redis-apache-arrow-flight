//go:build redisflightmodule && cgo && linux

package main

/*
#include <stdlib.h>
#include "bridge.h"
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"runtime"
	"strconv"
	"strings"
	"unsafe"

	"github.com/redis/redis-apache-arrow-flight/server"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func main() {}

//export startFlight
func startFlight(redis *C.RedisModuleCtx, port C.int) C.int {
	lis, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))))
	if err != nil {
		log.Printf("arrowflight: %v", err)
		return 0
	}
	go func() {
		if err := server.ServeModuleDatasets(lis, redisCaller(redis), redisHashReader(redis)); err != nil {
			log.Printf("arrowflight: %v", err)
		}
	}()
	return 1
}

func redisCaller(redis *C.RedisModuleCtx) server.DatasetRedisCall {
	return func(ctx context.Context, command string, args ...any) (any, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		argv := make([]C.FlightArg, len(args))
		var pins runtime.Pinner
		defer pins.Unpin()
		for i, a := range args {
			var data *byte
			var size int
			switch v := a.(type) {
			case []byte:
				data, size = unsafe.SliceData(v), len(v)
			case string:
				data, size = unsafe.StringData(v), len(v)
			case int64:
				s := strconv.FormatInt(v, 10)
				data, size = unsafe.StringData(s), len(s)
			case int:
				s := strconv.Itoa(v)
				data, size = unsafe.StringData(s), len(s)
			default:
				return nil, fmt.Errorf("unexpected Redis argument %T", a)
			}
			if size != 0 {
				pins.Pin(data)
				argv[i] = C.FlightArg{data: (*C.char)(unsafe.Pointer(data)), len: C.size_t(size)}
			}
		}
		name := C.CString(command)
		defer C.free(unsafe.Pointer(name))
		reply := C.FlightCall(redis, name, unsafe.SliceData(argv), C.size_t(len(argv)))
		if reply.owner == nil {
			return nil, status.Error(codes.Unavailable, "module Redis command unavailable")
		}
		defer C.FlightFreeReply(reply.owner)
		// Copy the reply after releasing the Redis lock. Redis owns the call
		// reply, and the decoded strings can outlive it.
		proto := strings.Clone(unsafe.String((*byte)(unsafe.Pointer(reply.data)), int(reply.len)))
		v, rest, err := parseReply(proto)
		if err == nil && rest != "" {
			return nil, errors.New("trailing data in Redis module reply")
		}
		return v, err
	}
}

func redisHashReader(redis *C.RedisModuleCtx) server.DatasetHashRead {
	return func(ctx context.Context, key string, fields ...string) ([]any, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var pins runtime.Pinner
		defer pins.Unpin()
		pin := func(s string) C.FlightArg {
			if s == "" {
				return C.FlightArg{}
			}
			data := unsafe.StringData(s)
			pins.Pin(data)
			return C.FlightArg{data: (*C.char)(unsafe.Pointer(data)), len: C.size_t(len(s))}
		}
		args := make([]C.FlightArg, len(fields))
		for i, field := range fields {
			args[i] = pin(field)
		}
		raw := make([]C.FlightHashValue, len(fields))
		values := unsafe.SliceData(raw)
		n := C.size_t(len(raw))
		switch C.FlightHashGet(redis, pin(key), unsafe.SliceData(args), n, values) {
		case C.FLIGHT_HASH_WRONG_TYPE:
			return nil, redisError("WRONGTYPE Operation against a key holding the wrong kind of value")
		case C.FLIGHT_HASH_UNAVAILABLE:
			return nil, status.Error(codes.Unavailable, "module Redis hash read unavailable")
		}

		// HashGet returns owned strings. Copy their contents after releasing
		// the server lock, then free all of the Redis strings together.
		defer C.FlightFreeHashValues(redis, values, n)
		result := make([]any, len(raw))
		for i, v := range raw {
			if v.owner != nil {
				result[i] = strings.Clone(unsafe.String((*byte)(unsafe.Pointer(v.data)), int(v.len)))
			}
		}
		return result, nil
	}
}

type redisError string

func (e redisError) Error() string { return string(e) }
func (redisError) RedisError()     {}

var errInvalidReply = errors.New("invalid RESP2 reply from Redis module")

// parseReply handles the RESP2 types returned by the dataset commands.
func parseReply(s string) (any, string, error) {
	line, rest, ok := strings.Cut(s, "\r\n")
	if !ok || line == "" {
		return nil, "", errInvalidReply
	}
	value := line[1:]
	switch line[0] {
	case '-':
		return nil, rest, redisError(value)
	case '+':
		return value, rest, nil
	case ':':
		n, err := strconv.ParseInt(value, 10, 64)
		return n, rest, err
	case '$', '*':
		n, err := strconv.Atoi(value)
		if err != nil || n < -1 || n > len(rest) {
			return nil, "", errInvalidReply
		}
		if n == -1 {
			return nil, rest, nil
		}
		if line[0] == '$' {
			if len(rest)-n < 2 || rest[n:n+2] != "\r\n" {
				return nil, "", errInvalidReply
			}
			return rest[:n], rest[n+2:], nil
		}
		values := make([]any, n)
		for i := range values {
			values[i], rest, err = parseReply(rest)
			if err != nil {
				return nil, "", err
			}
		}
		return values, rest, nil
	default:
		return nil, "", errInvalidReply
	}
}
