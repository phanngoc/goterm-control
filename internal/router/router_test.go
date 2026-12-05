package router

import (
	"context"
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/agent"
)

func TestParseKeyword(t *testing.T) {
	for _, c := range []struct {
		in, out string
		kw      Keyword
	}{
		{"#kỹ viết lại hàm này", "viết lại hàm này", KeyDeep},
		{"tóm tắt giúp #nhanh", "tóm tắt giúp", KeyFast},
		{"#KY phân tích", "phân tích", KeyDeep},
		{"làm hết #max đi", "làm hết đi", KeyMax},
		{"issue #123 và #kyc", "issue #123 và #kyc", KeyNone},
		{"không có gì", "không có gì", KeyNone},
	} {
		kw, out := ParseKeyword(c.in)
		if kw != c.kw || out != c.out {
			t.Errorf("%q → %q %q, want %q %q", c.in, kw, out, c.kw, c.out)
		}
	}
}

func route(r *Router, s Signals) Decision { return r.Route(context.Background(), s) }

func TestRulesPickTiers(t *testing.T) {
	r := New(Config{}, nil)
	for _, c := range []struct {
		s    Signals
		want Tier
	}{
		{Signals{Kind: KindRoom, Text: "hôm nay mấy giờ?"}, T0},
		{Signals{Kind: KindRoom, Text: "ok"}, T0},
		{Signals{Kind: KindRoom, Text: "soạn email gửi khách về lịch giao hàng tuần sau"}, T1},
		{Signals{Kind: KindRoom, Text: "sửa bug đăng nhập trong api", RepoAttached: true}, T2},
		{Signals{Kind: KindRoom, Text: "nghiên cứu giá token các model và so sánh chi phí cho doanh nghiệp vừa và nhỏ ở Việt Nam"}, T2},
		{Signals{Kind: KindTask, Text: "x", Attempt: 2}, T2},
		{Signals{Kind: KindRoom, Text: "x", Goal: true}, T2},
		{Signals{Kind: KindTitle, Text: "anything"}, T0},
		{Signals{Kind: KindRoom, Text: "hôm nay mấy giờ?", RoomMode: "ky"}, T2},
		{Signals{Kind: KindSchedule, Text: "báo cáo doanh số hằng ngày"}, T1},
	} {
		if d := route(r, c.s); d.Tier != c.want || !d.Applied {
			t.Errorf("%+v → %s (%s, applied %v), want %s", c.s, d.Tier, d.Reason, d.Applied, c.want)
		}
	}
}

func TestKeywordsWinAndPlanCaps(t *testing.T) {
	r := New(Config{}, nil)
	d := route(r, Signals{Kind: KindRoom, Text: "sửa bug api", RepoAttached: true, Keyword: KeyFast, TurnCap: 100})
	if d.Tier != T0 || d.Rules != T2 || d.Label != "Nhanh" || d.Model != "claude-haiku-5-5" {
		t.Fatalf("#nhanh: %+v", d)
	}
	d = route(r, Signals{Kind: KindRoom, Text: "x", Keyword: KeyMax, TurnCap: 100, MaxTurnCap: 300})
	if d.Tier != T2 || d.Cap != 300 || d.Effort != "max" || d.Model != "claude-opus-5-5" {
		t.Fatalf("#max: %+v", d)
	}
	// Free reaches T0 only, and #max does not raise its cap.
	d = route(r, Signals{Kind: KindRoom, Text: "x", Keyword: KeyMax, MaxTier: T0, TurnCap: 20, MaxTurnCap: 0})
	if d.Tier != T0 || d.Cap != 20 {
		t.Fatalf("#max on Free: %+v", d)
	}
}

func TestStickyNeverStepsDownInsideTheCacheWindow(t *testing.T) {
	r := New(Config{}, nil)
	now := time.Now()
	r.now = func() time.Time { return now }
	s := Signals{Kind: KindRoom, Session: "th1", Text: "sửa bug api", RepoAttached: true}
	if d := route(r, s); d.Tier != T2 {
		t.Fatalf("first turn %s", d.Tier)
	}
	s.Text = "ok cảm ơn"
	if d := route(r, s); d.Tier != T2 || d.Reason != "sticky" {
		t.Fatalf("follow-up %s (%s), want sticky T2", d.Tier, d.Reason)
	}
	now = now.Add(2 * time.Hour)
	if d := route(r, s); d.Tier != T0 {
		t.Fatalf("after the cache window %s, want T0", d.Tier)
	}
	// "sai rồi" escalates one step from where the conversation is.
	if d := route(r, Signals{Kind: KindRoom, Session: "th1", Text: "sai rồi"}); d.Tier != T1 || d.Reason != "escalate" {
		t.Fatalf("escalation %s (%s)", d.Tier, d.Reason)
	}
}

func TestShadowAndInternalModes(t *testing.T) {
	r := New(Config{Mode: ModeOn, InternalMode: ModeShadow}, nil)
	d := route(r, Signals{Kind: KindRoom, Text: "ok", Internal: true})
	if d.Applied || d.Model != "" || d.Tier != T0 {
		t.Fatalf("internal shadow: %+v", d)
	}
	if d := route(r, Signals{Kind: KindRoom, Text: "ok", Internal: true, Keyword: KeyDeep}); !d.Applied || d.Tier != T2 {
		t.Fatalf("a keyword in shadow mode must apply: %+v", d)
	}
	var nilRouter *Router
	if d := nilRouter.Route(context.Background(), Signals{}); d.Applied || d.Model != "" {
		t.Fatalf("nil router: %+v", d)
	}
	off := New(Config{Mode: ModeOff}, nil)
	if d := route(off, Signals{Kind: KindRoom, Text: "ok"}); d.Applied || d.Tier != "" {
		t.Fatalf("off: %+v", d)
	}
}

type fakeLLM struct{ reply string }

func (f fakeLLM) Stream(ctx context.Context, p agent.StreamParams) (<-chan agent.StreamEvent, error) {
	ch := make(chan agent.StreamEvent, 1)
	ch <- agent.StreamEvent{Type: "text", Text: f.reply}
	close(ch)
	return ch, nil
}

func TestClassifierOnlyWhenRulesAreUnsure(t *testing.T) {
	r := New(Config{Classifier: true}, fakeLLM{reply: "T2"})
	long := "Mình đang cân nhắc chuyện mở rộng thị trường cho sản phẩm. Thị trường miền Trung có nhiều khách hàng tiềm năng nhưng đối thủ cũng mạnh, còn miền Nam thì cạnh tranh gay gắt hơn về giá cả và kênh phân phối. Bạn nghĩ hướng nào hợp lý trong năm tới khi ngân sách có hạn và đội ngũ còn mỏng, và nên ưu tiên những gì trước tiên để không bị dàn trải nguồn lực quá mức trong giai đoạn đầu?"
	if d := route(r, Signals{Kind: KindRoom, Text: long}); d.Tier != T2 || d.Reason != "classifier" {
		t.Fatalf("unsure text: %s (%s)", d.Tier, d.Reason)
	}
	if d := route(r, Signals{Kind: KindRoom, Text: "ok"}); d.Reason == "classifier" {
		t.Fatal("a clear rule must not call the classifier")
	}
}
