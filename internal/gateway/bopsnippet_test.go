package gateway

import "testing"

func TestBOPSnippetIsPlain(t *testing.T) {
	got := snippet("🛠 Bắt đầu: **App lỗi** (high)\n\n📇 [Ticket · App lỗi](/admin/business/rec_38f8fb5ca5604431a6a6) · `rec_38f8fb5ca5604431a6a6`", 80)
	if got != "🛠 Bắt đầu: App lỗi (high)" {
		t.Fatalf("%q", got)
	}
	if g := snippet("Xem [Xuất hoá đơn](/admin/business/rec_cd6bc42e19e04a05b160) nhé", 80); g != "Xem Xuất hoá đơn nhé" {
		t.Fatalf("%q", g)
	}
}
