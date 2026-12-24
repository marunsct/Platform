// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"maps"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/store"
)

// levelTTL is how long a replica shows an app's isolation level before it works it out again.
const levelTTL = time.Minute

// maxLevels bounds the levels a replica remembers.
const maxLevels = 10_000

// levelCache holds the isolation levels organisations are shown (store.PublicLevels), which every load of a portal's app
// list asks for. A level depends on where the organisation's own data is kept, so it is held per organisation and app.
// Operators read theirs fresh (store.AppIsolation). The zero value is ready.
type levelCache struct {
	mu     sync.Mutex
	now    func() time.Time // nil: time.Now
	max    int              // 0: maxLevels
	levels map[levelKey]cachedLevel
	resets int
}

type levelKey struct {
	tenant uuid.UUID
	app    string
}

type cachedLevel struct {
	level store.PublicLevel
	at    time.Time
}

type loadLevels func(context.Context, uuid.UUID, []string) (map[string]store.PublicLevel, error)

// get answers the levels of these apps for an organisation, reading those it does not hold with load. The caller must
// already have checked that the organisation may see the apps.
func (c *levelCache) get(ctx context.Context, tid uuid.UUID, slugs []string, load loadLevels) (map[string]store.PublicLevel, error) {
	out := map[string]store.PublicLevel{}
	var missing []string
	c.mu.Lock()
	now := c.time()
	for _, slug := range slugs {
		if l, ok := c.levels[levelKey{tid, slug}]; ok && now.Sub(l.at) < levelTTL {
			out[slug] = l.level
		} else {
			missing = append(missing, slug)
		}
	}
	resets := c.resets
	c.mu.Unlock()
	if len(missing) == 0 {
		return out, nil
	}
	read, err := load(ctx, tid, missing)
	if err != nil {
		return nil, err
	}
	maps.Copy(out, read)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.resets != resets { // read before what the reset is about
		return out, nil
	}
	c.makeRoom(len(read), now)
	for slug, l := range read {
		c.levels[levelKey{tid, slug}] = cachedLevel{l, now}
	}
	return out, nil
}

// reset forgets every level: a test of an app was recorded here.
func (c *levelCache) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.levels = nil
	c.resets++
}

func (c *levelCache) time() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// makeRoom drops what is out of date when n more do not fit, and everything when that is not enough. The caller holds mu.
func (c *levelCache) makeRoom(n int, now time.Time) {
	limit := c.max
	if limit == 0 {
		limit = maxLevels
	}
	if len(c.levels)+n > limit {
		maps.DeleteFunc(c.levels, func(_ levelKey, l cachedLevel) bool { return now.Sub(l.at) >= levelTTL })
	}
	if c.levels == nil || len(c.levels)+n > limit {
		c.levels = map[levelKey]cachedLevel{}
	}
}
