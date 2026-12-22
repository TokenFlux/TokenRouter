package rediscache

import (
	"context"
	"fmt"
	"strconv"

	"github.com/redis/go-redis/v9"

	"github.com/TokenFlux/TokenRouter/internal/billing"
)

// moveHoldScript redistributes one logical reservation as a single Redis
// operation. A late retry cannot recreate a released or expired attempt.
// KEYS lists the old buckets followed by the destinations. ARGV contains
// the request ID, clock, old count, old owners and destination amounts.
const moveHoldScript = `
local request, now, n = ARGV[1], tonumber(ARGV[2]), tonumber(ARGV[3])
local prior, deadline, complete = {}, nil, true
local function live(key)
    local raw = redis.call('HGET', key, request)
    if not raw then return nil end
    local amount, expiry, owner = string.match(raw, '^([^:]+):(%d+):(.+)$')
    if not expiry or tonumber(expiry) <= now then return nil end
    return owner, tonumber(expiry), amount
end
for i = 1, n do
    local owner, expiry = live(KEYS[i])
    if owner ~= ARGV[3+i] then
        complete = false
    else
        prior[KEYS[i]] = true
        deadline = math.min(deadline or expiry, expiry)
    end
end
-- A retry after a lost acknowledgement can observe the completed move.
-- Accept that exact result without extending it or writing a missing field.
local replay = #KEYS > n
for i = n+1, #KEYS do
    local owner, _, amount = live(KEYS[i])
    if owner ~= ARGV[4] or amount ~= ARGV[3+i] then replay = false end
    if owner and not prior[KEYS[i]] then complete = false end
    prior[KEYS[i]] = nil
end
if not complete then
    if replay and not next(prior) then return 1 end
    return 0
end
for i = 1, n do redis.call('HDEL', KEYS[i], request) end
for i = n+1, #KEYS do
    redis.call('HSET', KEYS[i], request, ARGV[3+i]..':'..deadline..':'..ARGV[4])
    if redis.call('TTL', KEYS[i]) < deadline-now then
        redis.call('EXPIRE', KEYS[i], deadline-now)
    end
end
return 1
`

// Reallocate pipelines the owner-fenced moves while the payer gate prevents
// local reservations from observing an intermediate funding split.
func (s *CostHoldStore) Reallocate(ctx context.Context, moves []billing.HoldReplacement) ([]bool, error) {
	now := s.nowUnix()
	commands := make([]*redis.Cmd, len(moves))
	_, err := s.rdb.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		for i, mv := range moves {
			if len(mv.Previous) == 0 {
				return fmt.Errorf("missing existing reservation")
			}
			keys := make([]string, 0, len(mv.Previous)+len(mv.Amounts))
			args := []any{mv.Previous[0].RequestID, now, len(mv.Previous)}
			for _, id := range mv.Previous {
				keys = append(keys, costHoldKey(id.Bucket))
				args = append(args, id.Owner)
			}
			for bucket, amount := range mv.Amounts {
				keys = append(keys, costHoldKey(bucket))
				args = append(args, strconv.FormatFloat(amount, 'f', 8, 64))
			}
			commands[i] = pipe.Eval(ctx, moveHoldScript, keys, args...)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	applied := make([]bool, len(moves))
	for i, cmd := range commands {
		v, err := cmd.Int()
		if err != nil {
			return nil, err
		}
		applied[i] = v == 1
	}
	return applied, nil
}
