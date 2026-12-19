package main

// Rewards sessions for Don't Starve Together.
//
// What the lobby can see: a client-hosted DST world broadcasts its listing and keeps it alive,
// and the listing's `players` field is the host's own roster, a Lua table string that names each
// connected player by Klei user id (`netid="KU_xxxxxxxx"`). Joiners and the host talk UDP to each
// other, so that roster is the only membership the server ever observes. A player counts once per
// room after REWARDS_SESSION_MIN (3 minutes) of unbroken time in a live listing together with at
// least one other player this host can map to an OpenPak account.
//
// Mapping: kuid is a one-way hash of the BAAS user id, so LoginViaSwitch remembers KU -> BAAS id
// in Postgres (kustore.go) when KLEI_DATABASE_URL is set, loaded at start. Unmapped players are left
// out (and so do not count as the second player). Nothing is guessed: a roster entry that is not a
// KU id kleid minted for a logged-in console is ignored.
//
// The room is the listing row plus the time its world was written, so a host that restarts its
// world (same guid) starts a new room and a new dedupe key.

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	emit "github.com/openpak/rewards-emit"

	"openpak/klei/redact"
)

// kuBacking is where the KU -> BAAS map survives a restart (Postgres in production).
type kuBacking interface {
	upsert(ctx context.Context, ku, baas string) error
	load(ctx context.Context) (map[string]string, error)
}

// baasStore remembers which BAAS user a Klei user id was minted for, in memory and, once a backing
// store is attached, durably. Writes that cannot reach the store (not attached yet, or the database
// is down) are kept pending, logged at error level, and written through the next time the store is
// reachable (flush, called on every set and by the reconnect loop).
type baasStore struct {
	mu      sync.Mutex
	by      map[string]string
	pending map[string]string
	back    kuBacking
}

// attach loads the persisted map, makes later sets write through to it, and flushes what was pending.
func (b *baasStore) attach(ctx context.Context, back kuBacking) error {
	m, err := back.load(ctx)
	if err != nil {
		return err
	}
	b.mu.Lock()
	if b.by == nil {
		b.by = map[string]string{}
	}
	for k, v := range m {
		if _, mine := b.pending[k]; !mine {
			b.by[k] = v
		}
	}
	b.back = back
	b.mu.Unlock()
	b.flush(ctx)
	return nil
}

func (b *baasStore) set(ku, baas string) {
	b.mu.Lock()
	if b.by == nil {
		b.by = map[string]string{}
	}
	if b.pending == nil {
		b.pending = map[string]string{}
	}
	b.by[ku] = baas
	b.pending[ku] = baas
	b.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	b.flush(ctx)
}

// flush writes the pending entries to the store, keeping any that fail.
func (b *baasStore) flush(ctx context.Context) {
	b.mu.Lock()
	back := b.back
	todo := make(map[string]string, len(b.pending))
	for k, v := range b.pending {
		todo[k] = v
	}
	b.mu.Unlock()
	if len(todo) == 0 {
		return
	}
	if back == nil {
		log.Printf("[klei] ERROR Klei-id map store not connected: %d entries held in memory only until it is", len(todo))
		return
	}
	for k, v := range todo {
		if err := back.upsert(ctx, k, v); err != nil {
			log.Printf("[klei] ERROR persisting the Klei-id map failed (%d entries pending, will retry): %v", len(todo), redact.Err(err))
			return
		}
		b.mu.Lock()
		if b.pending[k] == v {
			delete(b.pending, k)
		}
		b.mu.Unlock()
	}
}

func (b *baasStore) get(ku string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.by[ku]
}

// rosterIDs matches the Klei user ids in a listing's `players` Lua string.
var rosterIDs = regexp.MustCompile(`(?:netid|userid)\s*=\s*["'](KU_[A-Za-z0-9_-]{8})["']`)

func rosterKUs(players string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range rosterIDs.FindAllStringSubmatch(players, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	return out
}

// rewardRooms is the live listings as rewards rooms.
func (s *server) rewardRooms(now time.Time) []emit.Room {
	s.lobbies.mu.Lock()
	defer s.lobbies.mu.Unlock()
	var rooms []emit.Room
	for id, l := range s.lobbies.rows {
		if !l.written || now.Sub(l.seen) > listingTTL {
			continue
		}
		room := emit.Room{ID: fmt.Sprintf("dst:%s@%d", id, l.created.Unix())}
		players, _ := l.data["players"].(string)
		for _, ku := range rosterKUs(players) {
			if baas := s.baas.get(ku); baas != "" {
				room.Players = append(room.Players, emit.Identity{Namespace: "switch", Subject: baas})
			}
		}
		rooms = append(rooms, room)
	}
	sort.Slice(rooms, func(i, j int) bool { return rooms[i].ID < rooms[j].ID })
	return rooms
}

const (
	sessionMetric      = "game_sessions.dont-starve-together"
	metricHosted       = "dst_sessions_hosted"
	metricParty        = "dst_party_sessions"
	metricSeasons      = "dst_seasons_played"
	metricCaves        = "dst_caves_sessions"
	defaultSessionMin  = 3 * time.Minute
)

var knownSeasons = map[string]bool{
	"autumn": true,
	"winter": true,
	"spring": true,
	"summer": true,
}

type dstRoomSnap struct {
	ID       string
	HostBAAS string
	Players  []string // sorted unique mapped BAAS ids
	Season   string   // allowlisted season, or ""
	HasCaves bool
}

func (s *server) dstRoomSnapshots(now time.Time) []dstRoomSnap {
	s.lobbies.mu.Lock()
	defer s.lobbies.mu.Unlock()
	var snaps []dstRoomSnap
	for id, l := range s.lobbies.rows {
		if !l.written || now.Sub(l.seen) > listingTTL {
			continue
		}
		playersStr, _ := l.data["players"].(string)
		seen := map[string]bool{}
		var players []string
		for _, ku := range rosterKUs(playersStr) {
			if baas := s.baas.get(ku); baas != "" && !seen[baas] {
				seen[baas] = true
				players = append(players, baas)
			}
		}
		sort.Strings(players)
		hostKU, _ := l.data["host"].(string)
		hostBAAS := ""
		if b := s.baas.get(hostKU); b != "" && seen[b] {
			hostBAAS = b
		}
		season := strings.ToLower(strings.TrimSpace(str(l.data["season"])))
		if !knownSeasons[season] {
			season = ""
		}
		hasCaves := false
		if sec, ok := l.data["secondaries"].(map[string]any); ok && len(sec) > 0 {
			hasCaves = true
		}
		snaps = append(snaps, dstRoomSnap{
			ID:       fmt.Sprintf("dst:%s@%d", id, l.created.Unix()),
			HostBAAS: hostBAAS,
			Players:  players,
			Season:   season,
			HasCaves: hasCaves,
		})
	}
	sort.Slice(snaps, func(i, j int) bool { return snaps[i].ID < snaps[j].ID })
	return snaps
}

type milestoneClock struct {
	metric  string
	since   map[string]time.Time
	emitted map[string]bool
	saver   clockSaver
}

func newMilestoneClock(metric string) *milestoneClock {
	return &milestoneClock{
		metric:  metric,
		since:   map[string]time.Time{},
		emitted: map[string]bool{},
		saver:   clockSaver{metric: metric},
	}
}

func (c *milestoneClock) state() emit.State {
	since := make(map[string]time.Time, len(c.since))
	for k, v := range c.since {
		since[k] = v
	}
	emitted := make([]string, 0, len(c.emitted))
	for k := range c.emitted {
		emitted = append(emitted, k)
	}
	sort.Strings(emitted)
	return emit.State{Since: since, Emitted: emitted}
}

func (c *milestoneClock) restore(raw []byte) {
	var st emit.State
	if json.Unmarshal(raw, &st) != nil {
		return
	}
	for k, v := range st.Since {
		c.since[k] = v
	}
	for _, k := range st.Emitted {
		c.emitted[k] = true
	}
	c.saver.mu.Lock()
	c.saver.last = raw
	c.saver.mu.Unlock()
}

func (c *milestoneClock) erase(baas []string) {
	mine := func(k string) bool {
		for _, b := range baas {
			if strings.HasSuffix(k, "\x00switch\x00"+b) {
				return true
			}
		}
		return false
	}
	for k := range c.since {
		if mine(k) {
			delete(c.since, k)
		}
	}
	for k := range c.emitted {
		if mine(k) {
			delete(c.emitted, k)
		}
	}
	c.saver.mu.Lock()
	c.saver.last = nil
	c.saver.mu.Unlock()
}

type milestoneEntry struct {
	key      string // "<scope>\x00switch\x00<baas>" (compatible with scrubClock)
	baas     string
	distinct string
}

func (c *milestoneClock) step(now time.Time, min time.Duration, entries []milestoneEntry, rw *emit.Client) int {
	seen := make(map[string]bool, len(entries))
	emittedNow := 0
	for _, e := range entries {
		seen[e.key] = true
		if c.emitted[e.key] {
			continue
		}
		start, ok := c.since[e.key]
		if !ok {
			c.since[e.key] = now
			continue
		}
		if now.Sub(start) >= min {
			c.emitted[e.key] = true
			delete(c.since, e.key)
			if rw != nil {
				rw.Event(emit.Event{
					ID:     fmt.Sprintf("%s:%s:%s", c.metric, e.distinct, e.baas),
					Metric: c.metric,
					Player: &emit.Identity{Namespace: "switch", Subject: e.baas},
					Keys:   []string{e.distinct},
				})
			}
			emittedNow++
		}
	}
	for k := range c.since {
		if !seen[k] {
			delete(c.since, k)
		}
	}
	c.saver.save(c.state())
	return emittedNow
}

type dstRewardsTracker struct {
	mu      sync.Mutex
	rw      *emit.Client
	min     time.Duration
	hosted  *milestoneClock
	party   *milestoneClock
	seasons *milestoneClock
	caves   *milestoneClock
}

func sessionMinDuration(min time.Duration) time.Duration {
	if min > 0 {
		return min
	}
	if s := strings.TrimSpace(os.Getenv("REWARDS_SESSION_MIN")); s != "" {
		if d, err := time.ParseDuration(s); err == nil && d > 0 {
			return d
		}
	}
	return defaultSessionMin
}

func newDSTRewardsTracker(rw *emit.Client, min time.Duration) *dstRewardsTracker {
	return &dstRewardsTracker{
		rw:      rw,
		min:     sessionMinDuration(min),
		hosted:  newMilestoneClock(metricHosted),
		party:   newMilestoneClock(metricParty),
		seasons: newMilestoneClock(metricSeasons),
		caves:   newMilestoneClock(metricCaves),
	}
}

func (t *dstRewardsTracker) clocks() []*milestoneClock {
	return []*milestoneClock{t.hosted, t.party, t.seasons, t.caves}
}

func (t *dstRewardsTracker) restore(ctx context.Context, db clockBacking) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, c := range t.clocks() {
		raw, err := db.loadClock(ctx, c.metric)
		if err != nil {
			return err
		}
		if raw != nil {
			c.restore(raw)
		}
	}
	return nil
}

func (t *dstRewardsTracker) attach(db clockBacking) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, c := range t.clocks() {
		c.saver.attach(db)
	}
}

func (t *dstRewardsTracker) erase(baas []string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, c := range t.clocks() {
		c.erase(baas)
	}
}

func (t *dstRewardsTracker) tick(now time.Time, snaps []dstRoomSnap) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	var hosted, party, seasons, caves []milestoneEntry
	for _, r := range snaps {
		if len(r.Players) < 2 {
			continue
		}
		if r.HostBAAS != "" {
			hosted = append(hosted, milestoneEntry{
				key:      r.ID + "\x00switch\x00" + r.HostBAAS,
				baas:     r.HostBAAS,
				distinct: r.ID,
			})
		}
		if len(r.Players) >= 4 {
			for _, b := range r.Players {
				party = append(party, milestoneEntry{
					key:      r.ID + "\x00switch\x00" + b,
					baas:     b,
					distinct: r.ID,
				})
			}
		}
		if r.Season != "" {
			for _, b := range r.Players {
				seasons = append(seasons, milestoneEntry{
					key:      "season:" + r.Season + "\x00switch\x00" + b,
					baas:     b,
					distinct: r.Season,
				})
			}
		}
		if r.HasCaves {
			for _, b := range r.Players {
				caves = append(caves, milestoneEntry{
					key:      r.ID + "\x00switch\x00" + b,
					baas:     b,
					distinct: r.ID,
				})
			}
		}
	}
	n := 0
	n += t.hosted.step(now, t.min, hosted, t.rw)
	n += t.party.step(now, t.min, party, t.rw)
	n += t.seasons.step(now, t.min, seasons, t.rw)
	n += t.caves.step(now, t.min, caves, t.rw)
	return n
}

// runSessions saves the clock after every tick and starts the watcher.
func (s *server) runSessions(ctx context.Context, sess *emit.Sessions, every time.Duration) {
	sess.SetOnTick(func(st emit.State) {
		s.clock.save(st)
		if s.milestones != nil {
			s.milestones.tick(time.Now(), s.dstRoomSnapshots(time.Now()))
		}
	})
	sess.Watch(ctx, every, func() []emit.Room { return s.rewardRooms(time.Now()) })
}
