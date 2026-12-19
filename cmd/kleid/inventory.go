package main

// The player's DST cosmetics, from Rewards (card openpak/prds#141). Rewards owns who has what (a points purchase, a mission,
// an admin gift); kleid only asks. The player is named by network identity (namespace switch, subject = the BAAS user id the
// Klei id was minted for), so no account id is stored here. Each inventory request revalidates the wallet. During an outage only cosmetics can be reused.

import (
	"context"
	"encoding/json"
	"errors"
	emit "github.com/openpak/rewards-emit"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"

	accountv1 "github.com/openpak/account-api/openpak/account/v1"
)

const rewardsGame = "dst"

func loadPackContents() map[string][]string {
	m := map[string][]string{}
	path := strings.TrimSpace(os.Getenv("KLEI_PACKS_FILE"))
	if path == "" {
		path = "/data/dst-packs.json"
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return m
	}
	if err := json.Unmarshal(b, &m); err != nil {
		log.Printf("klei: ignoring invalid pack file %s: %v", path, err)
		return map[string][]string{}
	}
	return m
}

// packContents maps Shop pack refs to item grants, loaded from KLEI_PACKS_FILE (/data/dst-packs.json default).
var packContents = loadPackContents()

// expand turns owned Rewards items into the item keys the game lists: a pack is not kept, its contents are.
func expand(refs []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(k string) {
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	for _, r := range refs {
		if items, ok := packContents[r]; ok {
			for _, i := range items {
				add(i)
			}
			continue
		}
		add(r)
	}
	return out
}

type invEntry struct {
	balance       int64
	account       string
	types         []string
	subject, etag string
	stale         time.Time // and usable if Rewards cannot be reached until this
}

type rewardsInventory struct {
	base, key string
	http      *http.Client
	now       func() time.Time
	mu        sync.Mutex
	by        map[string]invEntry // Klei user id -> answer
	shopItems []ShopItem
	shopUntil time.Time
}

// newRewardsInventory reads the Rewards adapter URL (REWARDS_ADAPTER_URL, falling back to
// SHOP_CORE_REWARDS_URL and REWARDS_EVENTS_URL) and REWARDS_EVENTS_KEY. Separating the adapter
// URL from REWARDS_EVENTS_URL lets event emission go through emitd while /internal/v1/adapter/*
// calls (shop, inventory, redeem) reach rewards directly.
func newRewardsInventory() *rewardsInventory {
	base := firstEnv("REWARDS_ADAPTER_URL", "SHOP_CORE_REWARDS_URL", "REWARDS_EVENTS_URL")
	base = strings.TrimRight(base, "/")
	key := os.Getenv("REWARDS_EVENTS_KEY")
	if key == "" {
		if f := os.Getenv("REWARDS_EVENTS_KEY_FILE"); f != "" {
			if b, err := os.ReadFile(f); err == nil {
				key = strings.TrimSpace(string(b))
			}
		}
	}
	if base == "" || key == "" {
		return nil
	}
	return &rewardsInventory{base: base, key: key, http: &http.Client{Timeout: 4 * time.Second}, now: time.Now, by: map[string]invEntry{}}
}

func firstEnv(names ...string) string {
	for _, n := range names {
		if v := strings.TrimSpace(os.Getenv(n)); v != "" {
			return v
		}
	}
	return ""
}

func (r *rewardsInventory) wallet() emit.Wallet {
	return emit.Wallet{Profile: emit.Profile{Game: rewardsGame, Namespace: "switch", Currency: "BOLTS", Inventory: true, Shop: true, Redeem: true}, URL: r.base, Key: r.key, HTTP: r.http}
}

func (r *rewardsInventory) owned(ctx context.Context, ku, baas string) ([]string, int64) {
	if baas == "" {
		return nil, 0
	}
	r.mu.Lock()
	e := r.by[ku]
	r.mu.Unlock()
	if e.subject != baas {
		e = invEntry{}
	}
	inv, err := r.wallet().InventoryFor(ctx, baas, e.etag)
	if err != nil {
		log.Printf("[klei] rewards inventory: %v", err)
		if r.now().Before(e.stale) {
			return e.types, 0
		}
		return nil, 0
	}
	if !inv.Unchanged {
		var refs []string
		for _, item := range append(inv.Owned, inv.Base...) {
			if item.GameRef != "" {
				refs = append(refs, item.GameRef)
			}
		}
		e = invEntry{subject: baas, etag: inv.ETag, account: inv.Account, balance: inv.Balance, types: expand(refs)}
	}
	e.stale = r.now().Add(24 * time.Hour)
	r.mu.Lock()
	r.by[ku] = e
	r.mu.Unlock()
	return e.types, e.balance
}

// drop forgets the players of an account: the next GetAllItems asks Rewards again.
func (r *rewardsInventory) drop(account string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for ku, e := range r.by {
		if e.account == account {
			e.etag = "" // keep the stale copy for an outage
			r.by[ku] = e
			n++
		}
	}
	return n
}

// evictKUs deletes cached inventory entries for the erased Klei user ids.
func (r *rewardsInventory) evictKUs(kus map[string]bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for ku := range kus {
		delete(r.by, ku)
	}
}

// follow drops cached inventories on `entitlement_changed` for this game until ctx ends. It starts at the stream's current
// position (a restart has an empty cache anyway) and reconnects with the last version it saw.
func (r *rewardsInventory) follow(ctx context.Context) {
	addr, key := os.Getenv("ACCOUNT_GRPC_ADDR"), os.Getenv("ACCOUNT_INTERNAL_KEY")
	if addr == "" || key == "" {
		log.Printf("[klei] no account core: inventory revalidation only")
		return
	}
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		log.Printf("[klei] ERROR account events: %v", err)
		return
	}
	defer conn.Close()
	ev := accountv1.NewEventsClient(conn)
	authed := func(c context.Context) context.Context {
		return metadata.AppendToOutgoingContext(c, "x-internal-key", key)
	}
	var since uint64
	started := false
	for ctx.Err() == nil {
		if !started {
			v, err := headVersion(authed(ctx), ev)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				log.Printf("[klei] account core head version: %v; retrying in 5s", err)
				select {
				case <-ctx.Done():
				case <-time.After(5 * time.Second):
				}
				continue
			}
			since, started = v, true
			log.Printf("[klei] account core event stream ready at version %d", since)
		}
		stream, err := ev.SubscribeAccountEvents(authed(ctx), &accountv1.SubscribeAccountEventsRequest{SinceVersion: since})
		for err == nil {
			var e *accountv1.InvalidationEvent
			if e, err = stream.Recv(); err != nil {
				break
			}
			if v := e.GetVersion(); v > since {
				since = v
			}
			if e.GetType() == "entitlement_changed" && e.GetSubjectId() == rewardsGame {
				if n := r.drop(e.GetAccountId()); n > 0 {
					log.Printf("[klei] inventory refreshed for %d player(s) after entitlement_changed", n)
				}
			}
		}
		if ctx.Err() == nil {
			log.Printf("[klei] account events: %v (reconnecting)", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
		}
	}
}

// headVersion walks PollEvents from 0 to find the real current high-water mark.
// Passing a huge SinceVersion like 1<<62 does not work because account's Poll clamps
// MaxVersion = max(MaxVersion, sinceVersion), which would skip every future event.
func headVersion(ctx context.Context, ev accountv1.EventsClient) (uint64, error) {
	var since uint64
	for {
		pc, cancel := context.WithTimeout(ctx, 5*time.Second)
		resp, err := ev.PollEvents(pc, &accountv1.PollEventsRequest{SinceVersion: since, Limit: 1000})
		cancel()
		if err != nil {
			return 0, err
		}
		if mv := resp.GetMaxVersion(); mv > since {
			since = mv
		}
		if len(resp.GetEvents()) < 1000 {
			return since, nil
		}
	}
}

// ---- the Shop: packs on sale for points, bought through Rewards ----

// ShopItem is a Shop pack priced in points.
type ShopItem struct {
	GameRef string `json:"game_ref"`
	Price   int    `json:"price"`
}

// shop lists what Rewards sells for this game, cached five minutes (a price change reaches the Shop screen within that).
func (r *rewardsInventory) shop(ctx context.Context) []ShopItem {
	r.mu.Lock()
	if r.now().Before(r.shopUntil) {
		items := r.shopItems
		r.mu.Unlock()
		return items
	}
	r.mu.Unlock()
	out, err := r.wallet().Offers(ctx, "shop")
	if err != nil {
		log.Printf("[klei] rewards shop list failed: %v", err)
		return nil
	}
	var items []ShopItem
	for _, i := range out.Items {
		if i.Slot == "pack" && i.Price > 0 {
			items = append(items, ShopItem{GameRef: i.GameRef, Price: i.Price})
		}
	}
	r.mu.Lock()
	r.shopItems, r.shopUntil = items, r.now().Add(5*time.Minute)
	r.mu.Unlock()
	return items
}

// purchase buys a pack for points. Errors are the game's codes: E_BALANCE_MISMATCH (not enough points), E_PRICE_MISMATCH (the price
// changed, the item is not for sale or is already owned). balance is the player's points after a purchase.
func (r *rewardsInventory) purchase(ctx context.Context, ku, baas, ref, transID string, expected *int) (balance int64, code string) {
	if expected == nil || transID == "" {
		return 0, "E_PRICE_MISMATCH"
	}
	out, err := r.wallet().Buy(ctx, baas, ref, transID, *expected)
	r.mu.Lock()
	if e, ok := r.by[ku]; ok {
		e.etag = ""
		r.by[ku] = e
	}
	r.mu.Unlock()
	if err == nil {
		return out.Balance, ""
	}
	var refusal *emit.Refusal
	if errors.As(err, &refusal) {
		switch refusal.Status {
		case http.StatusPaymentRequired:
			return 0, "E_BALANCE_MISMATCH"
		case http.StatusConflict, http.StatusNotFound, http.StatusBadRequest:
			return 0, "E_PRICE_MISMATCH"
		}
	}
	log.Printf("[klei] rewards purchase: %v", err)
	return 0, "E_UNAVAILABLE"
}
