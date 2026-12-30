package httpseam

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/pyjeebz/prescale/internal/redact"
	"github.com/pyjeebz/prescale/internal/store"
)

func TestCopies(t *testing.T) {
	const id = "3f2504e0-4f89-41d3-9a0c-0305e82c3301"
	flow := store.Flow{
		Trigger: store.Exchange{Request: store.Request{
			Method: "POST", URL: "http://app/checkout?session_id=s_77",
			Header: http.Header{"Idempotency-Key": {id}, "X-Trace": {"t_1"}},
			Body:   store.Body(`{"cart_id":"cart_1","email":"ada@example.com","sku":"mug-12","note":"order","user_id":"u_9"}`),
		}},
		Calls: []store.Call{{Exchange: store.Exchange{Response: store.Response{Body: store.Body(`{"id":"ch_1","items":[{"id":"mug-12"}],"object":"charge"}`)}}}},
	}
	usual := NewCopies(flow, UsualNames)
	for _, tt := range []struct{ text, second string }{
		{`{"cart_id":"cart_1"}`, `{"cart_id":"cart_1-0002"}`},
		{"/carts/cart_1/pay?s=s_77", "/carts/cart_1-0002/pay?s=s_77-0002"},
		{"charge-cart_1", "charge-cart_1-0002"},
		{"cart_12 and xcart_1", "cart_12 and xcart_1"},
		{id, "3f2504e0-4f89-41d3-9a0c-000000000002"},
		{`{"id":"ch_1"}`, `{"id":"ch_1-0002"}`},
		{`{"sku":"mug-12","user_id":"u_9","email":"ada@example.com"}`, `{"sku":"mug-12","user_id":"u_9","email":"ada@example.com"}`},
	} {
		if got := usual.Personalize(tt.text, 2); got != tt.second {
			t.Errorf("second copy of %s is %s, want %s", tt.text, got, tt.second)
		}
		if got := usual.Restore(tt.second, 2); got != tt.text {
			t.Errorf("restoring %s gave %s, want %s", tt.second, got, tt.text)
		}
		if got := usual.Personalize(tt.text, 1); got != tt.text {
			t.Errorf("the first copy changed to %s", got)
		}
		want := 2
		if tt.text == tt.second {
			want = 0
		}
		if got := usual.Owner("nothing here", tt.second); got != want {
			t.Errorf("owner of %s = %d, want %d", tt.second, got, want)
		}
	}
	for n := range 1000 {
		text := usual.Personalize(`{"cart":"cart_1"}`, n+1)
		if got := usual.Owner(text); got != n+1 {
			t.Fatalf("owner of %s = %d, want %d", text, got, n+1)
		}
	}

	chosen := NewCopies(flow, []string{"Email"})
	form := "to=" + "ada%40example.com" + "&cart=cart_1"
	second := chosen.Personalize(form, 2)
	if second != "to=ada%2B0002%40example.com&cart=cart_1" || chosen.Restore(second, 2) != form || chosen.Owner(second) != 2 {
		t.Errorf("form for copy 2 = %s, back = %s, owner = %d", second, chosen.Restore(second, 2), chosen.Owner(second))
	}

	if NewCopies(flow, nil).Any() {
		t.Error("an empty list should leave every copy identical")
	}
	var none *Copies
	if none.Personalize("cart_1", 2) != "cart_1" || none.Owner("cart_1-0002") != 0 || none.Any() {
		t.Error("a nil Copies should change nothing")
	}
}

func TestShapeIgnoresWhatChangesEachTry(t *testing.T) {
	shapeOf := func(body string) string {
		s, err := newStubs(redact.New(), []store.Call{{Exchange: store.Exchange{Request: store.Request{Method: "POST", URL: "http://x/orders", Body: store.Body(body)}}}})
		if err != nil {
			t.Fatal(err)
		}
		return s.all[0].shape
	}
	base := `{"sku":"mug","at":"2026-12-28T10:00:01Z","try":"%s"}`
	a := shapeOf(fmt.Sprintf(base, "3f2504e0-4f89-41d3-9a0c-0305e82c3301"))
	b := shapeOf(fmt.Sprintf(strings.Replace(base, "10:00:01", "10:00:09", 1), "11111111-2222-4333-8444-555555555555"))
	if a != b {
		t.Error("a new time and ID made it look like a different call")
	}
	if a == shapeOf(strings.Replace(fmt.Sprintf(base, "x"), "mug", "hat", 1)) {
		t.Error("different products look like the same call")
	}
}

func TestMixed(t *testing.T) {
	flow := store.Flow{Trigger: store.Exchange{Request: store.Request{URL: "http://app/x", Body: store.Body(`{"cart_id":"cart_1","order_id":"0b8f7c52-91c4-4c0e-8f39-4a3b2c1d0e9f","event_id":"ann1@x.test"}`)}}}
	c := NewCopies(flow, UsualNames)
	for _, tt := range []struct {
		copies []int
		want   bool
	}{{[]int{1}, false}, {[]int{7}, false}, {[]int{7, 7}, false}, {[]int{1, 7}, true}, {[]int{7, 12}, true}, {nil, false}} {
		for _, id := range []string{"cart_1", "0b8f7c52-91c4-4c0e-8f39-4a3b2c1d0e9f", "ann1@x.test"} {
			text := "for"
			for _, n := range tt.copies {
				text += " " + c.Personalize(id, n) + ","
			}
			if got := c.Mixed(text); got != tt.want {
				t.Errorf("%q: %v, want %v", text, got, tt.want)
			}
		}
	}
	if (*Copies)(nil).Mixed("cart_1") {
		t.Error("without copies there is nothing to mix up")
	}
}
