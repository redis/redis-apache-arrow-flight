#include "bridge.h"
#include "redismodule.h"
#include "_cgo_export.h"

int RedisModule_OnLoad(RedisModuleCtx *ctx, RedisModuleString **argv, int argc) {
    if (RedisModule_Init(ctx, "arrowflight", 1, REDISMODULE_APIVER_1) != REDISMODULE_OK)
        return REDISMODULE_ERR;

    int flags = RedisModule_GetContextFlags(ctx);
    if (!(flags & REDISMODULE_CTX_FLAGS_SERVER_STARTUP) ||
        (flags & (REDISMODULE_CTX_FLAGS_CLUSTER | REDISMODULE_CTX_FLAGS_SLAVE))) {
        RedisModule_Log(ctx, "warning", "Load arrowflight at standalone Redis startup");
        return REDISMODULE_ERR;
    }

    long long port = 8815;
    if (argc > 1 || (argc == 1 &&
        (RedisModule_StringToLongLong(argv[0], &port) != REDISMODULE_OK ||
         port < 1024 || port > 65535))) {
        RedisModule_Log(ctx, "warning", "Expected one optional Flight port (1024-65535)");
        return REDISMODULE_ERR;
    }

    RedisModuleCtx *worker = RedisModule_GetDetachedThreadSafeContext(ctx);
    if (!startFlight(worker, (int)port)) {
        RedisModule_FreeThreadSafeContext(worker);
        return REDISMODULE_ERR;
    }
    return REDISMODULE_OK;
}

int RedisModule_OnUnload(RedisModuleCtx *ctx) {
    RedisModule_Log(ctx, "warning", "Restart Redis to unload arrowflight");
    return REDISMODULE_ERR;
}

// Both entry points must check the instance role while holding the server lock.
static int flightRedisReady(RedisModuleCtx *ctx) {
    int flags = RedisModule_GetContextFlags(ctx);
    return !(flags & (REDISMODULE_CTX_FLAGS_LOADING | REDISMODULE_CTX_FLAGS_SLAVE));
}

FlightReply FlightCall(RedisModuleCtx *ctx, const char *command,
                       const FlightArg *args, size_t argc) {
    FlightReply result = {0};
    RedisModule_ThreadSafeContextLock(ctx);
    if (!flightRedisReady(ctx)) {
        RedisModule_ThreadSafeContextUnlock(ctx);
        return result;
    }

    RedisModuleString **argv = RedisModule_Alloc(argc * sizeof(*argv));
    for (size_t i = 0; i < argc; i++)
        argv[i] = RedisModule_CreateString(NULL, args[i].data, args[i].len);

    // Propagate writes to AOF/replication and return command errors as replies.
    result.owner = RedisModule_Call(ctx, command, "!MEv", argv, argc);
    for (size_t i = 0; i < argc; i++)
        RedisModule_FreeString(NULL, argv[i]);
    RedisModule_Free(argv);
    if (result.owner)
        result.data = RedisModule_CallReplyProto(result.owner, &result.len);
    RedisModule_ThreadSafeContextUnlock(ctx);
    return result;
}

void FlightFreeReply(RedisModuleCallReply *reply) {
    RedisModule_FreeCallReply(reply);
}

FlightHashStatus FlightHashGet(RedisModuleCtx *ctx, FlightArg name,
                               const FlightArg *fields, size_t count,
                               FlightHashValue *values) {
    FlightHashStatus status = FLIGHT_HASH_OK;
    RedisModule_ThreadSafeContextLock(ctx);
    if (!flightRedisReady(ctx)) {
        RedisModule_ThreadSafeContextUnlock(ctx);
        return FLIGHT_HASH_UNAVAILABLE;
    }

    RedisModuleString *key_name = RedisModule_CreateString(NULL, name.data, name.len);
    RedisModuleKey *key = RedisModule_OpenKey(ctx, key_name, REDISMODULE_READ);
    if (key) {
        if (RedisModule_KeyType(key) != REDISMODULE_KEYTYPE_HASH) {
            status = FLIGHT_HASH_WRONG_TYPE;
        } else {
            for (size_t i = 0; i < count; i++) {
                RedisModuleString *field = RedisModule_CreateString(NULL, fields[i].data, fields[i].len);
                RedisModule_HashGet(key, REDISMODULE_HASH_NONE, field, &values[i].owner, NULL);
                RedisModule_FreeString(NULL, field);
                if (values[i].owner)
                    values[i].data = RedisModule_StringPtrLen(values[i].owner, &values[i].len);
            }
        }
        RedisModule_CloseKey(key);
    }
    RedisModule_FreeString(NULL, key_name);
    RedisModule_ThreadSafeContextUnlock(ctx);
    return status;
}

void FlightFreeHashValues(RedisModuleCtx *ctx, FlightHashValue *values, size_t count) {
    RedisModule_ThreadSafeContextLock(ctx);
    for (size_t i = 0; i < count; i++) {
        if (values[i].owner)
            RedisModule_FreeString(NULL, values[i].owner);
    }
    RedisModule_ThreadSafeContextUnlock(ctx);
}
