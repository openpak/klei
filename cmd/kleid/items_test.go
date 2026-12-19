package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func itemsPost(t *testing.T, s *server, path string) (int, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	s.route(w, httptest.NewRequest(http.MethodPost, "http://items.kleientertainment.com"+path, strings.NewReader(`{"ClientToken":"secret"}`)))
	m := map[string]any{}
	json.Unmarshal(w.Body.Bytes(), &m)
	return w.Code, m
}

func TestItemsAreOffByDefault(t *testing.T) {
	t.Setenv("KLEI_ITEMS", "")
	if code, _ := itemsPost(t, &server{}, "/clientitems/DST/GetAllItems"); code != 404 {
		t.Fatalf("default: %d", code)
	}
}

// The client reads "Error" as a boolean that must be present and false (nso 0x188b04, 0x181574): a string or a
// missing key is an error reply. Item entries need a numeric ItemID and a string ItemType.
func TestItemRepliesHaveTheShapeTheClientReads(t *testing.T) {
	t.Setenv("KLEI_ITEMS", "probe")
	t.Setenv("KLEI_ITEMS_TEST", "wilson_formal, walter_detective")
	s := &server{secret: []byte("test-secret")}
	ku := kuid("baas-1")
	w0 := httptest.NewRecorder()
	s.route(w0, httptest.NewRequest(http.MethodPost, "http://items.kleientertainment.com/clientitems/DST/GetAllItems", strings.NewReader(`{"ClientToken":"`+s.mintToken(ku)+`"}`)))
	var own map[string]any
	json.Unmarshal(w0.Body.Bytes(), &own)
	if own["UserID"] != ku {
		t.Fatalf("UserID = %v, want the user the token names (%s)", own["UserID"], ku)
	}
	code, m := itemsPost(t, s, "/clientitems/DST/GetAllItems")
	if code != 200 || m["Error"] != false || m["Unchanged"] != false {
		t.Fatalf("GetAllItems: %d %v", code, m)
	}
	items, _ := m["Items"].([]any)
	if len(items) != 2 {
		t.Fatalf("items: %v", m["Items"])
	}
	first := items[0].(map[string]any)
	if first["ItemType"] != "wilson_formal" {
		t.Fatalf("item: %v", first)
	}
	if _, ok := first["ItemID"].(float64); !ok {
		t.Fatalf("ItemID is not a number: %v", first["ItemID"])
	}
	if first["ItemID"] == items[1].(map[string]any)["ItemID"] {
		t.Fatal("two item types share an ItemID")
	}
	if code, m = itemsPost(t, s, "/clientitems/DST/DailyGift"); code != 200 || m["Error"] != false || m["GiftReceived"] != false {
		t.Fatalf("DailyGift: %d %v", code, m)
	}
	if code, m = itemsPost(t, s, "/gameevents/DontStarveTogether/KeyValuesGetMulti"); code != 200 || m["Events"] == nil {
		t.Fatalf("KeyValuesGetMulti: %d %v", code, m)
	}
	// The Shop's clock check wants the real time (a fixed value would raise the "clock is wrong" popup), on GET.
	w := httptest.NewRecorder()
	s.route(w, httptest.NewRequest(http.MethodGet, "http://items.kleientertainment.com/iap/dst/GetShopEpoch", nil))
	var ep map[string]any
	json.Unmarshal(w.Body.Bytes(), &ep)
	if tm, ok := ep["Time"].(float64); w.Code != 200 || !ok || tm < float64(time.Now().Unix()-5) || tm > float64(time.Now().Unix()+5) {
		t.Fatalf("GetShopEpoch: %d %s", w.Code, w.Body.String())
	}
	// Nothing to settle: a completed purchase with no items, Error false.
	if code, m = itemsPost(t, s, "/iap/DST/PurchaseCreateAndComplete"); code != 200 || m["Error"] != false || m["Message"] != "Purchase Completed" || len(m["Items"].([]any)) != 0 {
		t.Fatalf("PurchaseCreateAndComplete: %d %v", code, m)
	}
	// Pricing stays a 404 unless asked for; asked for, it lists a def per test item and Error is false.
	if code, _ = itemsPost(t, s, "/iap/DST/GetPricingInfo"); code != 404 {
		t.Fatalf("pricing without the switch: %d", code)
	}
	t.Setenv("KLEI_ITEMS_PRICING", "on")
	code, m = itemsPost(t, s, "/iap/DST/GetPricingInfo")
	defs, _ := m["IAPDefs"].([]any)
	if code != 200 || m["Error"] != false || len(defs) != 3 {
		t.Fatalf("pricing: %d %v", code, m)
	}
	// Nothing for the player: the list is empty but the reply still has Error false.
	t.Setenv("KLEI_ITEMS_TEST", "")
	if _, m = itemsPost(t, s, "/clientitems/DST/GetAllItems"); m["Error"] != false {
		t.Fatalf("empty inventory: %v", m)
	}
	// With no test item the pricing reply still has one def (an empty IAPDefs is an error to the client).
	code, m = itemsPost(t, s, "/iap/DST/GetPricingInfo")
	if defs, _ := m["IAPDefs"].([]any); code != 200 || len(defs) != 1 {
		t.Fatalf("pricing without test items: %d %v", code, m)
	}
}

// KLEI_ITEMS=rewards: GetAllItems lists what Rewards says the player owns (asked by network identity), revalidated on every read and
// dropped when the account's entitlement changes; a player Rewards does not know owns nothing.
func TestInventoryFromRewards(t *testing.T) {
	calls := 0
	owned := []string{"wilson_formal"}
	rw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("X-Internal-Key") != "k" || r.URL.Query().Get("game") != "dst" || r.URL.Query().Get("namespace") != "switch" || r.URL.Query().Get("subject") != "baas-1" {
			http.Error(w, "no", 401)
			return
		}
		if calls == 2 && r.Header.Get("If-None-Match") == `"first"` {
			w.WriteHeader(304)
			return
		}
		w.Header().Set("ETag", `"first"`)
		o := []map[string]any{}
		for _, t := range owned {
			o = append(o, map[string]any{"game_ref": t})
		}
		json.NewEncoder(w).Encode(map[string]any{"account": "acc-1", "balance": 42, "owned": o, "base": []any{}})
	}))
	defer rw.Close()
	t.Setenv("KLEI_ITEMS", "rewards")
	now := time.Now()
	s := &server{secret: []byte("s"), inv: &rewardsInventory{base: rw.URL, key: "k", http: rw.Client(), now: func() time.Time { return now }, by: map[string]invEntry{}}}
	ku := kuid("baas-1")
	s.baas.set(ku, "baas-1")
	list := func() []any {
		w := httptest.NewRecorder()
		s.route(w, httptest.NewRequest(http.MethodPost, "http://items.kleientertainment.com/clientitems/DST/GetAllItems", strings.NewReader(`{"ClientToken":"`+s.mintToken(ku)+`"}`)))
		var m map[string]any
		json.Unmarshal(w.Body.Bytes(), &m)
		if m["Error"] != false {
			t.Fatalf("reply: %v", m)
		}
		return m["Items"].([]any)
	}
	if it := list(); len(it) != 1 || it[0].(map[string]any)["ItemType"] != "wilson_formal" {
		t.Fatalf("owned: %v", it)
	}
	if len(list()) != 1 || calls != 2 {
		t.Fatalf("rewards asked %d times times, want 2", calls)
	}
	owned = []string{"wilson_formal", "walter_formal"}
	s.inv.drop("acc-1") // entitlement_changed
	if it := list(); len(it) != 2 || calls != 3 {
		t.Fatalf("after the event: %v (calls %d)", it, calls)
	}
	// Rewards down: the last answer is served; a player never seen gets nothing.
	rw.Close()
	now = now.Add(2 * time.Minute)
	if _, points := s.inv.owned(context.Background(), ku, "baas-1"); points != 0 {
		t.Fatal("outage exposed cached points")
	}
	if got, _ := s.inv.owned(context.Background(), ku, "different"); len(got) != 0 {
		t.Fatal("cached another identity")
	}
	if it := list(); len(it) != 2 {
		t.Fatalf("outage: %v", it)
	}
	s.baas.set(kuid("baas-2"), "baas-2")
	if got, _ := s.inv.owned(context.Background(), kuid("baas-2"), "baas-2"); len(got) != 0 {
		t.Fatalf("unknown player: %v", got)
	}
}

// The in-game Shop sells Rewards' packs for points: priced as IAPDefs in the game's BOLTS, the balance is the player's points, a purchase
// goes through Rewards (one ledger) and owning a pack lists the items it gives.
func TestShopSellsRewardsPacksForPoints(t *testing.T) {
	orig := packContents
	t.Cleanup(func() { packContents = orig })
	packContents = map[string][]string{
		"pack_wilson_formal": {"wilson_formalp", "body_wilson_formalp"},
	}
	balance := int64(100)
	var bought []string
	rw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/v1/adapter/shop":
			json.NewEncoder(w).Encode(map[string]any{"balance": 0, "items": []map[string]any{{"game_ref": "pack_wilson_formal", "slot": "pack", "price": 80}, {"game_ref": "wilson_formal", "slot": "skin", "price": 200}}})
		case "/internal/v1/adapter/inventory":
			o := []map[string]any{}
			for _, b := range bought {
				o = append(o, map[string]any{"game_ref": b})
			}
			json.NewEncoder(w).Encode(map[string]any{"account": "acc-1", "balance": balance, "owned": o})
		case "/internal/v1/adapter/redeem":
			var in struct {
				GameRef       string `json:"game_ref"`
				ExpectedPrice int    `json:"expected_price"`
			}
			json.NewDecoder(r.Body).Decode(&in)
			switch {
			case in.ExpectedPrice != 80:
				w.WriteHeader(409)
				json.NewEncoder(w).Encode(map[string]any{"code": "price_mismatch"})
			case balance < 80:
				w.WriteHeader(402)
				json.NewEncoder(w).Encode(map[string]any{"code": "insufficient", "balance": balance})
			default:
				balance -= 80
				bought = append(bought, in.GameRef)
				json.NewEncoder(w).Encode(map[string]any{"balance": balance})
			}
		}
	}))
	defer rw.Close()
	t.Setenv("KLEI_ITEMS", "rewards")
	t.Setenv("KLEI_ITEMS_PRICING", "on")
	s := &server{secret: []byte("s"), inv: &rewardsInventory{base: rw.URL, key: "k", http: rw.Client(), now: time.Now, by: map[string]invEntry{}}}
	ku := kuid("baas-1")
	s.baas.set(ku, "baas-1")
	tok := `{"ClientToken":"` + s.mintToken(ku) + `"`
	call := func(path, extra string) map[string]any {
		w := httptest.NewRecorder()
		s.route(w, httptest.NewRequest(http.MethodPost, "http://items.kleientertainment.com"+path, strings.NewReader(tok+extra+"}")))
		var m map[string]any
		json.Unmarshal(w.Body.Bytes(), &m)
		return m
	}
	// Pricing: the pack, in BOLTS, at its Rewards price (the skin slot is not a pack and is not listed), plus the placeholder.
	defs := call("/iap/DST/GetPricingInfo", "")["IAPDefs"].([]any)
	first := defs[0].(map[string]any)
	if len(defs) != 2 || first["ItemType"] != "pack_wilson_formal" || first["KleiCurrency"] != "BOLTS" || first["KleiCurrencyCost"] != float64(80) {
		t.Fatalf("defs: %v", defs)
	}
	inv := call("/clientitems/DST/GetAllItems", "")
	if cm := inv["CurrencyMap"].(map[string]any); cm["BOLTS"] != float64(100) || len(inv["Items"].([]any)) != 0 {
		t.Fatalf("inventory: %v", inv)
	}
	// Wrong currency: E_CURRENCY_MISMATCH. Wrong price: E_PRICE_MISMATCH.
	// Real Switch client sends ExpectedPrice as {"Name":"BOLTS","Amount":80} (v1.31.0 main.nso 0x281c10).
	if m := call("/iap/DST/PurchaseWithCurrency", `,"ItemType":"pack_wilson_formal","TransID":"t0","ExpectedPrice":{"Name":"SPOOLS","Amount":80}`); m["Error"] != true || m["ErrorCode"] != "E_CURRENCY_MISMATCH" {
		t.Fatalf("currency mismatch: %v", m)
	}
	if m := call("/iap/DST/PurchaseWithCurrency", `,"ItemType":"pack_wilson_formal","TransID":"t1","ExpectedPrice":{"Name":"BOLTS","Amount":50}`); m["Error"] != true || m["ErrorCode"] != "E_PRICE_MISMATCH" {
		t.Fatalf("price mismatch: %v", m)
	}
	if m := call("/iap/DST/PurchaseWithCurrency", `,"ItemType":"pack_wilson_formal","TransID":"t2","ExpectedPrice":{"Name":"BOLTS","Amount":80}`); m["Error"] != false || m["Message"] != "Purchase Completed" || m["NewCurrency"] != float64(20) {
		t.Fatalf("purchase: %v", m)
	} else {
		gotItems, _ := m["Items"].([]any)
		seen := map[string]bool{}
		for _, it := range gotItems {
			obj := it.(map[string]any)
			if _, ok := obj["ItemID"].(float64); !ok {
				t.Fatalf("purchase item missing numeric ItemID: %v", obj)
			}
			seen[obj["ItemType"].(string)] = true
		}
		if !seen["wilson_formalp"] || !seen["body_wilson_formalp"] || seen["pack_wilson_formal"] {
			t.Fatalf("purchase Items did not expand pack: %v", gotItems)
		}
	}
	// The purchase is at once in the inventory: the pack's items (the pack itself is not kept) and the points left.
	inv = call("/clientitems/DST/GetAllItems", "")
	types := map[string]bool{}
	for _, it := range inv["Items"].([]any) {
		types[it.(map[string]any)["ItemType"].(string)] = true
	}
	if !types["wilson_formalp"] || !types["body_wilson_formalp"] || types["pack_wilson_formal"] || inv["CurrencyMap"].(map[string]any)["BOLTS"] != float64(20) {
		t.Fatalf("after purchase: %v", inv)
	}
	// A purchase elsewhere must be visible even on an immediate reread.
	balance = 10
	if got := call("/clientitems/DST/GetAllItems", "")["CurrencyMap"].(map[string]any)["BOLTS"]; got != float64(10) {
		t.Fatalf("stale balance %v", got)
	}

	if m := call("/iap/DST/PurchaseWithCurrency", `,"ItemType":"pack_wilson_formal","TransID":"t3","ExpectedPrice":80`); m["Error"] != true || m["ErrorCode"] != "E_BALANCE_MISMATCH" {
		t.Fatalf("poor: %v", m)
	}
	// Probe mode never sells.
	t.Setenv("KLEI_ITEMS", "probe")
	w := httptest.NewRecorder()
	s.route(w, httptest.NewRequest(http.MethodPost, "http://items.kleientertainment.com/iap/DST/PurchaseWithCurrency", strings.NewReader(tok+"}")))
	if w.Code != 404 {
		t.Fatalf("probe mode purchase: %d", w.Code)
	}
}

// Buying any chest in packContents gives its expected item grants without keeping the pack ref.
func TestEveryChestExpandsToItsContents(t *testing.T) {
	orig := packContents
	t.Cleanup(func() { packContents = orig })
	packContents = map[string][]string{
		"pack_alpha": {"item_1", "item_2"},
		"pack_beta":  {"item_3"},
	}
	for pack, want := range packContents {
		got := expand([]string{pack})
		seen := map[string]bool{}
		for _, g := range got {
			seen[g] = true
		}
		for _, w := range want {
			if !seen[w] {
				t.Fatalf("%s: %s not delivered", pack, w)
			}
		}
		if seen[pack] {
			t.Fatalf("%s is kept as an item", pack)
		}
	}
}

func TestRewardsGrantsMatchWhatKleidDelivers(t *testing.T) {
	dir := t.TempDir()
	packsFile := dir + "/dst-packs.json"
	importFile := dir + "/dst-packs-import.json"
	if err := os.WriteFile(packsFile, []byte(`{"pack_alpha":["item_1","item_2"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(importFile, []byte(`{"items":[{"game_ref":"pack_alpha","grants":["item_1","item_2"]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KLEI_PACKS_FILE", packsFile)
	loaded := loadPackContents()
	raw, err := os.ReadFile(importFile)
	if err != nil {
		t.Fatal(err)
	}
	var cat struct {
		Items []struct {
			GameRef string   `json:"game_ref"`
			Grants  []string `json:"grants"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &cat); err != nil {
		t.Fatal(err)
	}
	for _, it := range cat.Items {
		if strings.Join(it.Grants, ",") != strings.Join(loaded[it.GameRef], ",") {
			t.Fatalf("%s: catalog says %v, kleid delivers %v", it.GameRef, it.Grants, loaded[it.GameRef])
		}
	}
}

func TestShopWalletCapability(t *testing.T) {
	s := &server{inv: &rewardsInventory{}}
	t.Setenv("KLEI_ITEMS", "rewards")
	for _, pricing := range []string{"off", "on"} {
		t.Setenv("KLEI_ITEMS_PRICING", pricing)
		w := httptest.NewRecorder()
		s.route(w, httptest.NewRequest(http.MethodGet, "http://items.kleientertainment.com/iap/dst/GetShopEpoch", nil))
		var ep map[string]any
		if json.Unmarshal(w.Body.Bytes(), &ep) != nil || ep["OpenPakWallet"] != (pricing == "on") {
			t.Fatalf("%s: %s", pricing, w.Body.String())
		}
	}
}

func TestKeyValuesCloudSync(t *testing.T) {
	t.Setenv("KLEI_ITEMS", "rewards")
	s := newServer(identityClient{}, "secret")
	ku := kuid("baas-kv-1")
	tok := s.mintToken(ku)

	postKV := func(path, body string) (int, map[string]any) {
		w := httptest.NewRecorder()
		s.route(w, httptest.NewRequest(http.MethodPost, "http://items.kleientertainment.com"+path, strings.NewReader(body)))
		var m map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &m)
		return w.Code, m
	}

	// Unauthenticated writes fail.
	if code, _ := postKV("/gameevents/DontStarveTogether/KeyValuesSet", `{"Token":"bad","Event":"SKILLTREE","Key":"wilson","Value":"abc"}`); code != 401 {
		t.Fatalf("unauth KeyValuesSet = %d, want 401", code)
	}
	if code, _ := postKV("/gameevents/DontStarveTogether/KeyValuesSetMulti", `{"Token":"bad","Events":{"COOKBOOK":{"a":"1"}}}`); code != 401 {
		t.Fatalf("unauth KeyValuesSetMulti = %d, want 401", code)
	}

	// Single set (Skill Tree).
	if code, _ := postKV("/gameevents/DontStarveTogether/KeyValuesSet", `{"Token":"`+tok+`","Event":"SKILLTREE","Key":"wilson","Value":"v1"}`); code != 200 {
		t.Fatalf("KeyValuesSet = %d, want 200", code)
	}
	// Multi set (Cookbook + PlantRegistry + one invalid event name).
	code, m := postKV("/gameevents/DontStarveTogether/KeyValuesSetMulti", `{"Token":"`+tok+`","Events":{"COOKBOOK":{"meatballs":"1"},"PLANTREGISTRY":{"carrot":"2"},"bad-event":{"x":"y"}}}`)
	if code != 200 {
		t.Fatalf("KeyValuesSetMulti = %d, want 200", code)
	}
	failed, _ := m["FailedEvents"].([]any)
	if len(failed) != 1 || failed[0] != "bad-event" {
		t.Fatalf("FailedEvents = %v, want [bad-event]", failed)
	}

	// GetMulti returns Events as an object keyed by event name with NO Error key.
	code, m = postKV("/gameevents/DontStarveTogether/KeyValuesGetMulti", `{"Token":"`+tok+`","Events":[{"Event":"SKILLTREE","Revision":0},{"Event":"COOKBOOK","Revision":0},{"Event":"SCRAPBOOK0","Revision":0}]}`)
	if code != 200 {
		t.Fatalf("KeyValuesGetMulti = %d", code)
	}
	if _, hasErr := m["Error"]; hasErr {
		t.Fatalf("KeyValuesGetMulti must omit Error on success: %v", m)
	}
	events, ok := m["Events"].(map[string]any)
	if !ok {
		t.Fatalf("Events must be a JSON object map, got %T: %v", m["Events"], m["Events"])
	}
	st := events["SKILLTREE"].(map[string]any)
	if st["Revision"] != float64(1) || st["KeyValues"].(map[string]any)["wilson"] != "v1" {
		t.Fatalf("SKILLTREE = %v", st)
	}
	cb := events["COOKBOOK"].(map[string]any)
	if cb["Revision"] != float64(1) || cb["KeyValues"].(map[string]any)["meatballs"] != "1" {
		t.Fatalf("COOKBOOK = %v", cb)
	}
	if _, exists := events["SCRAPBOOK0"]; exists {
		t.Fatalf("unwritten SCRAPBOOK0 should be omitted: %v", events["SCRAPBOOK0"])
	}

	// Asking with matching revision returns Unchanged: true.
	_, m = postKV("/gameevents/DontStarveTogether/KeyValuesGetMulti", `{"Token":"`+tok+`","Events":[{"Event":"SKILLTREE","Revision":1}]}`)
	st = m["Events"].(map[string]any)["SKILLTREE"].(map[string]any)
	if st["Unchanged"] != true {
		t.Fatalf("expected Unchanged: true for matching revision, got %v", st)
	}
}

func TestRewardsInventoryPrefersAdapterURL(t *testing.T) {
	t.Setenv("REWARDS_EVENTS_KEY", "secret")
	t.Setenv("REWARDS_EVENTS_URL", "http://openpak-emitd:20185/")
	t.Setenv("SHOP_CORE_REWARDS_URL", "http://openpak-rewards:20180/")
	t.Setenv("REWARDS_ADAPTER_URL", "")
	if got := newRewardsInventory().base; got != "http://openpak-rewards:20180" {
		t.Fatalf("fallback base = %q, want http://openpak-rewards:20180", got)
	}
	t.Setenv("REWARDS_ADAPTER_URL", "http://rewards-direct:20180/")
	if got := newRewardsInventory().base; got != "http://rewards-direct:20180" {
		t.Fatalf("explicit base = %q, want http://rewards-direct:20180", got)
	}
}
