package okf

import "testing"

func TestRankedSearch(t *testing.T) {
	b, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	put := func(p, title, body string) {
		if _, err := b.Write(WriteOptions{Path: p, Body: body, Frontmatter: map[string]any{"type": "Memory", "title": title, "tags": []any{"memory", "agent:r"}}}); err != nil {
			t.Fatal(err)
		}
	}
	put("/a/refunds.md", "Refund rules", "Full refunds are idempotent. Amounts are in cents.")
	put("/a/ship.md", "Shipping", "Costs in cents. Unrelated to a refund.")
	put("/a/pay.md", "PAY-12 follow-up", "ChargeCustomer(id) retries twice.")
	put("/a/uni.md", "退款规则", "全额退款是幂等的")
	for q, want := range map[string]string{
		"refunds idempotent": "/a/refunds.md", "cents refund": "/a/refunds.md", "are refunds idempotent?": "/a/refunds.md",
		"refunded cents": "/a/refunds.md", "pay-12": "/a/pay.md", "customer charge": "/a/pay.md", "chargecustomer": "/a/pay.md",
		"idempo": "/a/refunds.md", "tent. Amo": "/a/refunds.md", "退款": "/a/uni.md", "retry RETRIES": "/a/pay.md",
	} {
		got, err := b.Search(SearchOptions{Query: q, Recent: true, Under: "/a"})
		if err != nil || len(got) == 0 || got[0].Path != want {
			t.Errorf("%q: %v %v", q, got, err)
		}
	}
	for _, q := range []string{"zebra", "???", "memory zebra"} {
		if got, _ := b.Search(SearchOptions{Query: q}); len(got) != 0 {
			t.Errorf("%q found %s", q, got[0].Path)
		}
	}
	if got, err := b.Search(SearchOptions{Under: "/nothing-here"}); err != nil || len(got) != 0 {
		t.Error(got, err)
	}
}
