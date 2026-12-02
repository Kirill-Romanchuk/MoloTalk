// Package redisstore implements atomic presence leases on a single Redis server.
package redisstore

import (
	"context"
	"fmt"
	"strings"

	redis "github.com/redis/go-redis/v9"

	"github.com/MoloTeam/MoloTalk/backend/internal/presence"
)

const prefix = "molotalk:presence:v1:"
const deadlines = prefix + "deadlines"

var mutate = redis.NewScript(`
local time = redis.call('TIME')
local now = time[1]*1000 + math.floor(time[2]/1000)
local member, indexed, action = ARGV[1], ARGV[2], ARGV[3]
local function online()
  return redis.call('ZCOUNT', KEYS[1], '(' .. now, '+inf') > 0
end
if action == 'renew' then
  if redis.call('EXISTS', KEYS[3]) == 1 then return 0 end
  local wasOnline = online()
  local deadline = now + tonumber(ARGV[4])
  redis.call('ZADD', KEYS[1], deadline, member)
  redis.call('ZADD', KEYS[2], deadline, indexed)
  redis.call('SET', KEYS[4], '1')
  if not wasOnline then return 1 end
  return 0
end
if action == 'expire' then
  local deadline = tonumber(redis.call('ZSCORE', KEYS[2], indexed))
  if not deadline or deadline > now then return 0 end
else
  redis.call('SET', KEYS[3], '1', 'PX', 2 * tonumber(ARGV[4]))
end
redis.call('ZREM', KEYS[2], indexed)
redis.call('ZREM', KEYS[1], member)
if not online() and redis.call('DEL', KEYS[4]) == 1 then return -1 end
return 0
`)

var read = redis.NewScript(`
local time = redis.call('TIME')
local now = time[1]*1000 + math.floor(time[2]/1000)
local result = {}
for i,key in ipairs(KEYS) do
  result[i] = redis.call('ZCOUNT', key, '(' .. now, '+inf')
end
return result
`)

var due = redis.NewScript(`
local time = redis.call('TIME')
local now = time[1]*1000 + math.floor(time[2]/1000)
return redis.call('ZRANGEBYSCORE', KEYS[1], '-inf', now, 'LIMIT', 0, ARGV[1])
`)

type Store struct{ client *redis.Client }

func New(client *redis.Client) *Store { return &Store{client: client} }

func (s *Store) change(ctx context.Context, user, member, action string) (presence.Transition, error) {
	indexed := user + ":" + member
	keys := []string{prefix + "user:" + user, deadlines, prefix + "closed:" + indexed, prefix + "online:" + user}
	n, err := mutate.Run(ctx, s.client, keys, member, indexed, action, presence.LeaseTTL.Milliseconds()).Int()
	return presence.Transition(n), err
}

func (s *Store) Renew(ctx context.Context, c presence.Connection) (presence.Transition, error) {
	return s.change(ctx, c.UserID, c.SessionID+":"+c.ConnectionID, "renew")
}

func (s *Store) Disconnect(ctx context.Context, c presence.Connection) (presence.Transition, error) {
	return s.change(ctx, c.UserID, c.SessionID+":"+c.ConnectionID, "disconnect")
}

func (s *Store) Online(ctx context.Context, ids []string) ([]bool, error) {
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = prefix + "user:" + id
	}
	counts, err := read.Run(ctx, s.client, keys).Int64Slice()
	if err != nil {
		return nil, err
	}
	online := make([]bool, len(counts))
	for i, count := range counts {
		online[i] = count > 0
	}
	return online, nil
}

func (s *Store) Expire(ctx context.Context, limit int64) ([]string, error) {
	items, err := due.Run(ctx, s.client, []string{deadlines}, limit).StringSlice()
	if err != nil {
		return nil, err
	}
	var expired []string
	for _, item := range items {
		user, member, ok := strings.Cut(item, ":")
		if !ok {
			return expired, fmt.Errorf("invalid presence deadline")
		}
		change, err := s.change(ctx, user, member, "expire")
		if err != nil {
			return expired, err
		}
		if change == presence.Offline {
			expired = append(expired, user)
		}
	}
	return expired, nil
}
