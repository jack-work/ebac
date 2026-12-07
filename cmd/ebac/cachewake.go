package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"strings"
	"sync"

	"github.com/jack-work/ebac/sdk/model"
)

// cacheWaker turns a moved GitHub-cache entity into wakes of the critics
// that cache drives (#107) and of the goal beats listing its PR (#137): ebacd follows every entity form already
// (wake.Watcher); when the cache's own read keys change, each cache-driven
// critic that takes the PR (model.Critic.CacheTakes) is woken for it, and
// its round reads only that PR. It is the ONE place a cache-driven critic
// learns of a change between its slow cadence rounds (no discovery of its own).
type cacheWaker struct {
	// ReadGH reads an entity form's gh key.
	ReadGH func(ctx context.Context, formID string) (json.RawMessage, error)
	// Wake is sched.Scheduler.Wake: the critic's round for key is due.
	Wake func(critic, key string)
	Out  io.Writer

	mu   sync.Mutex
	ws   []*model.Critic
	refs map[string]entityRef // by entity form id: what PR it is (read once)
	seen map[string]bool      // cache critic + child key already reported as a new child
	wg   sync.WaitGroup
}

type entityRef struct {
	owner, repo, author, kind string
	number                    int
}

// Sync takes every critic listing (with wake.Watcher.Sync). A child of a
// cache that this listing shows for the first time (a new PR, or every child
// at ebacd's start) counts as moved: its birth write landed before any
// follow of it could see it (review B1), and a quiet PR may never move again.
func (c *cacheWaker) Sync(ws []*model.Critic) {
	c.mu.Lock()
	c.ws = ws
	if c.seen == nil {
		c.seen = map[string]bool{}
	}
	driven := map[string]bool{}
	for _, w := range ws {
		if w.CacheDriven() || (w.SourceName() == model.SourceGoalBeat && w.Cache != "") {
			driven[w.Cache] = true
		}
	}
	type child struct{ cache, key string }
	var fresh []child
	for _, w := range ws {
		if w.SourceName() != model.SourceGHCache || !driven[w.Name] {
			continue
		}
		for key, id := range w.Runtime.Children {
			if id == "" || c.seen[w.Name+"\x00"+key] {
				continue
			}
			c.seen[w.Name+"\x00"+key] = true
			fresh = append(fresh, child{w.Name, key})
		}
	}
	c.mu.Unlock()
	for _, f := range fresh {
		c.Moved(f.cache, f.key)
	}
}

// Moved is wake.Watcher.Moved: the cache critic's entity key moved. It
// never blocks the follow that reported it.
func (c *cacheWaker) Moved(cache, key string) {
	c.mu.Lock()
	var formID string
	var driven []*model.Critic
	for _, w := range c.ws {
		if w.Name == cache {
			formID = w.Runtime.Children[key]
		}
		if (w.CacheDriven() || w.SourceName() == model.SourceGoalBeat) && w.Cache == cache && !w.Runtime.Stopped && !w.Runtime.Archived && !w.NoAuthority {
			driven = append(driven, w)
		}
	}
	ref, known := c.refs[formID]
	c.mu.Unlock()
	if formID == "" || len(driven) == 0 {
		return
	}
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		if !known {
			r, err := c.resolve(formID)
			if err != nil {
				fmt.Fprintf(c.out(), "cache-wake: %s/%s (%s): %v\n", cache, key, formID, err)
				return
			}
			ref = r
			c.mu.Lock()
			if c.refs == nil {
				c.refs = map[string]entityRef{}
			}
			c.refs[formID] = ref
			c.mu.Unlock()
		}
		if ref.kind != "pr" {
			return
		}
		k := string(model.MakePRKey(ref.owner, ref.repo, ref.number))
		for _, w := range driven {
			if w.SourceName() == model.SourceGoalBeat {
				if w.GoalBeatTakes(ref.owner, ref.repo, ref.number) {
					c.Wake(w.Name, k) // a goal PR moved: the beat diffs its whole list (#137)
				}
				continue
			}
			if w.CacheTakes(ref.owner, ref.repo, ref.number, ref.author) {
				c.Wake(w.Name, k)
			}
		}
	}()
}

// resolve reads which PR an entity form is (its gh: kind, number, url, author).
func (c *cacheWaker) resolve(formID string) (entityRef, error) {
	raw, err := c.ReadGH(context.Background(), formID)
	if err != nil {
		return entityRef{}, err
	}
	var g struct {
		Kind   string `json:"kind"`
		Number int    `json:"number"`
		URL    string `json:"url"`
		Author string `json:"author"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		return entityRef{}, fmt.Errorf("gh unreadable: %w", err)
	}
	u, err := url.Parse(g.URL)
	if err != nil || g.Number <= 0 {
		return entityRef{}, fmt.Errorf("gh names no PR (url %q, number %d)", g.URL, g.Number)
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 {
		return entityRef{}, fmt.Errorf("gh url %q names no repo", g.URL)
	}
	return entityRef{owner: parts[0], repo: parts[1], author: g.Author, kind: g.Kind, number: g.Number}, nil
}

func (c *cacheWaker) out() io.Writer {
	if c.Out == nil {
		return io.Discard
	}
	return c.Out
}

// Wait blocks until every resolve started so far is done (tests).
func (c *cacheWaker) Wait() { c.wg.Wait() }
