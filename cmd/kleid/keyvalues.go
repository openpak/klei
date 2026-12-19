package main

// Cloud-synced player progression key-values (COOKBOOK, PLANTREGISTRY, SKILLTREE,
// SCRAPBOOK0..15, GENERIC_KV) on items.kleientertainment.com:
//
//   POST /gameevents/DontStarveTogether/KeyValuesGetMulti
//        req:  {"Token":"...","Events":[{"Event":"COOKBOOK","Revision":0},...]}
//        resp: {"Events":{"COOKBOOK":{"Revision":1,"KeyValues":{"k":"v"}},"SKILLTREE":{"Unchanged":true}}}
//              (Events is a JSON object keyed by event name, NOT an array; Error must be omitted on success;
//               recovered from v1.31.0 main.nso 0x1927a0-0x192940.)
//
//   POST /gameevents/DontStarveTogether/KeyValuesSet
//        req:  {"Token":"...","Event":"SKILLTREE","Key":"wilson","Value":"..."}
//        resp: {}
//
//   POST /gameevents/DontStarveTogether/KeyValuesSetMulti
//        req:  {"Token":"...","Events":{"COOKBOOK":{"k":"v"},...}}
//        resp: {"FailedEvents":[]}
//
// Backed in memory and persisted to Postgres (klei_keyvalues) when KLEI_DATABASE_URL is set.
// Scrubbed on account erasure (erase.go).

import (
	"context"
	"encoding/json"
	"log"
	"sort"
	"sync"
	"time"

	"openpak/klei/redact"
)

const (
	maxKVEventNameLen = 32
	maxKVKeyLen       = 128
	maxKVValLen       = 4096
	maxKVKeysPerEvent = 2048
)

type kvKey struct {
	ku    string
	event string
}

type kvRecord struct {
	Revision int64
	Data     map[string]string
}

type kvBacking interface {
	loadKV(ctx context.Context) (map[kvKey]kvRecord, error)
	upsertKV(ctx context.Context, ku, event string, rev int64, data map[string]string) error
}

type kvStore struct {
	mu      sync.Mutex
	rows    map[kvKey]kvRecord
	pending map[kvKey]kvRecord
	back    kvBacking
}

type kvGetReq struct {
	Event    string `json:"Event"`
	Revision int64  `json:"Revision"`
}

func validKVEvent(ev string) bool {
	if len(ev) == 0 || len(ev) > maxKVEventNameLen {
		return false
	}
	for i := 0; i < len(ev); i++ {
		c := ev[i]
		if !((c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

func cloneKVMap(src map[string]string) map[string]string {
	out := make(map[string]string, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func (s *kvStore) attach(ctx context.Context, back kvBacking) error {
	loaded, err := back.loadKV(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.rows == nil {
		s.rows = map[kvKey]kvRecord{}
	}
	for k, rec := range loaded {
		if _, mine := s.pending[k]; !mine {
			s.rows[k] = kvRecord{Revision: rec.Revision, Data: cloneKVMap(rec.Data)}
		}
	}
	s.back = back
	s.mu.Unlock()
	s.flush(ctx)
	return nil
}

func (s *kvStore) flush(ctx context.Context) {
	s.mu.Lock()
	back := s.back
	todo := make(map[kvKey]kvRecord, len(s.pending))
	for k, v := range s.pending {
		todo[k] = kvRecord{Revision: v.Revision, Data: cloneKVMap(v.Data)}
	}
	s.mu.Unlock()
	if len(todo) == 0 || back == nil {
		return
	}
	for k, rec := range todo {
		if err := back.upsertKV(ctx, k.ku, k.event, rec.Revision, rec.Data); err != nil {
			log.Printf("[klei] ERROR persisting keyvalues failed (%d pending, will retry): %v", len(todo), redact.Err(err))
			return
		}
		s.mu.Lock()
		if cur, ok := s.pending[k]; ok && cur.Revision == rec.Revision {
			delete(s.pending, k)
		}
		s.mu.Unlock()
	}
}

func (s *kvStore) set(ku, event, key, val string) bool {
	if ku == "" || !validKVEvent(event) || key == "" || len(key) > maxKVKeyLen || len(val) > maxKVValLen {
		return false
	}
	k := kvKey{ku: ku, event: event}
	s.mu.Lock()
	if s.rows == nil {
		s.rows = map[kvKey]kvRecord{}
	}
	if s.pending == nil {
		s.pending = map[kvKey]kvRecord{}
	}
	rec := s.rows[k]
	if rec.Data == nil {
		rec.Data = map[string]string{}
	}
	if _, exists := rec.Data[key]; !exists && len(rec.Data) >= maxKVKeysPerEvent {
		s.mu.Unlock()
		return false
	}
	rec.Data[key] = val
	rec.Revision++
	s.rows[k] = rec
	s.pending[k] = kvRecord{Revision: rec.Revision, Data: cloneKVMap(rec.Data)}
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	s.flush(ctx)
	return true
}

func (s *kvStore) setMulti(ku string, events map[string]map[string]string) []string {
	failed := []string{}
	if ku == "" {
		for ev := range events {
			failed = append(failed, ev)
		}
		sort.Strings(failed)
		return failed
	}
	s.mu.Lock()
	if s.rows == nil {
		s.rows = map[kvKey]kvRecord{}
	}
	if s.pending == nil {
		s.pending = map[kvKey]kvRecord{}
	}
	dirty := false
	for ev, kv := range events {
		if !validKVEvent(ev) {
			failed = append(failed, ev)
			continue
		}
		k := kvKey{ku: ku, event: ev}
		rec := s.rows[k]
		next := cloneKVMap(rec.Data)
		ok := true
		for key, val := range kv {
			if key == "" || len(key) > maxKVKeyLen || len(val) > maxKVValLen {
				ok = false
				break
			}
			if _, exists := next[key]; !exists && len(next) >= maxKVKeysPerEvent {
				ok = false
				break
			}
			next[key] = val
		}
		if !ok {
			failed = append(failed, ev)
			continue
		}
		if len(kv) == 0 {
			continue
		}
		rec.Data = next
		rec.Revision++
		s.rows[k] = rec
		s.pending[k] = kvRecord{Revision: rec.Revision, Data: cloneKVMap(rec.Data)}
		dirty = true
	}
	s.mu.Unlock()
	if dirty {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		s.flush(ctx)
	}
	sort.Strings(failed)
	return failed
}

func (s *kvStore) getMulti(ku string, reqs []kvGetReq) map[string]any {
	out := map[string]any{}
	if ku == "" {
		return out
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range reqs {
		if !validKVEvent(r.Event) {
			continue
		}
		rec, ok := s.rows[kvKey{ku: ku, event: r.Event}]
		if !ok || rec.Revision == 0 {
			continue
		}
		if r.Revision > 0 && r.Revision == rec.Revision {
			out[r.Event] = map[string]any{"Unchanged": true}
		} else {
			out[r.Event] = map[string]any{
				"Revision":  rec.Revision,
				"KeyValues": cloneKVMap(rec.Data),
			}
		}
	}
	return out
}

func (s *kvStore) erase(kus map[string]bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.rows {
		if kus[k.ku] {
			delete(s.rows, k)
		}
	}
	for k := range s.pending {
		if kus[k.ku] {
			delete(s.pending, k)
		}
	}
}

func (p *pgKU) loadKV(ctx context.Context) (map[kvKey]kvRecord, error) {
	rows, err := p.pool.Query(ctx, `SELECT ku, event, revision, data FROM klei_keyvalues`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[kvKey]kvRecord{}
	for rows.Next() {
		var ku, event, raw string
		var rev int64
		if err := rows.Scan(&ku, &event, &rev, &raw); err != nil {
			return nil, err
		}
		data := map[string]string{}
		if raw != "" {
			_ = json.Unmarshal([]byte(raw), &data)
		}
		out[kvKey{ku: ku, event: event}] = kvRecord{Revision: rev, Data: data}
	}
	return out, rows.Err()
}

func (p *pgKU) upsertKV(ctx context.Context, ku, event string, rev int64, data map[string]string) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = p.pool.Exec(ctx, `INSERT INTO klei_keyvalues (ku, event, revision, data, updated_at) VALUES ($1,$2,$3,$4,now())
		ON CONFLICT (ku, event) DO UPDATE SET revision = EXCLUDED.revision, data = EXCLUDED.data, updated_at = now()`,
		ku, event, rev, string(raw))
	return err
}
