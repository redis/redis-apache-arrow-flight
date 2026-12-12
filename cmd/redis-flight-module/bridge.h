#ifndef FLIGHT_BRIDGE_H
#define FLIGHT_BRIDGE_H

#include <stddef.h>

typedef struct RedisModuleCtx RedisModuleCtx;
typedef struct RedisModuleCallReply RedisModuleCallReply;
typedef struct RedisModuleString RedisModuleString;

typedef struct {
    const char *data;
    size_t len;
} FlightArg;

typedef struct {
    RedisModuleCallReply *owner;
    const char *data;
    size_t len;
} FlightReply;

FlightReply FlightCall(RedisModuleCtx *ctx, const char *command,
                       const FlightArg *args, size_t argc);
void FlightFreeReply(RedisModuleCallReply *reply);

typedef struct {
    RedisModuleString *owner;
    const char *data;
    size_t len;
} FlightHashValue;

typedef enum {
    FLIGHT_HASH_OK,
    FLIGHT_HASH_WRONG_TYPE,
    FLIGHT_HASH_UNAVAILABLE
} FlightHashStatus;

FlightHashStatus FlightHashGet(RedisModuleCtx *ctx, FlightArg key,
                               const FlightArg *fields, size_t count,
                               FlightHashValue *values);
void FlightFreeHashValues(RedisModuleCtx *ctx, FlightHashValue *values, size_t count);

#endif
