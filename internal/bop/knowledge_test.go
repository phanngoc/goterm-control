package bop

import (
	"errors"
	"strings"
	"testing"
)

func TestNotesVersionsAndMentions(t *testing.T) {
	s := crm(t)
	acme := rec(t, s, "company", map[string]any{"name": "Acme"})
	beta := rec(t, s, "company", map[string]any{"name": "Beta"})
	n, err := s.CreateNote(member, NoteInput{Record: acme.ID, Title: "Kickoff",
		Body: "Acme muốn tích hợp. Đối thủ là @" + beta.ID + " và rec_00000000000000000000."})
	if err != nil {
		t.Fatal(err)
	}
	if len(n.Mentions) != 1 || n.Mentions[0] != beta.ID {
		t.Fatalf("mentions = %v (unknown ids must not link)", n.Mentions)
	}
	n2, err := s.UpdateNote(member, n.ID, NoteInput{Body: "Rewritten", BaseVersion: 1})
	if err != nil || n2.Version != 2 || n2.Title != "Kickoff" || len(n2.Mentions) != 0 {
		t.Fatalf("update: %v %+v", err, n2)
	}
	if _, err := s.UpdateNote(member, n.ID, NoteInput{Body: "stale", BaseVersion: 1}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale edit: %v", err)
	}
	h, _ := s.NoteHistory(member, n.ID)
	if len(h) != 2 || !strings.Contains(h[1].Body, "tích hợp") {
		t.Fatalf("history: %+v", h)
	}
	if _, err := s.Note(other, n.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-workspace note: %v", err)
	}
}

func TestPageTree(t *testing.T) {
	s := crm(t)
	root, _ := s.CreateNote(member, NoteInput{Title: "Handbook"})
	child, err := s.CreateNote(member, NoteInput{Title: "Onboarding", Parent: root.ID})
	if err != nil {
		t.Fatal(err)
	}
	top, _ := s.Notes(member, "", "")
	under, _ := s.Notes(member, "", root.ID)
	if len(top) != 1 || len(under) != 1 || under[0].ID != child.ID {
		t.Fatalf("tree: top=%v under=%v", top, under)
	}
	if _, err := s.UpdateNote(member, root.ID, NoteInput{Parent: root.ID}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("self parent: %v", err)
	}
}

func TestSearchRecordsAndNotes(t *testing.T) {
	s := crm(t)
	acme := rec(t, s, "company", map[string]any{"name": "Công ty Khách Hàng Acme"})
	s.CreateNote(member, NoteInput{Title: "Quy trình hoàn tiền", Body: "Khách hàng gửi yêu cầu qua email"})
	hits, err := s.Search(member, "khach hang", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 {
		t.Fatalf("hits: %+v", hits)
	}
	if hits, _ := s.Search(member, "acm", "record", 0); len(hits) != 1 || hits[0].ID != acme.ID {
		t.Fatalf("prefix search: %+v", hits)
	}
	// FTS syntax in input is text, not an operator.
	if _, err := s.Search(member, `acme" OR "x`, "", 0); err != nil {
		t.Fatalf("hostile query: %v", err)
	}
	if hits, _ := s.Search(other, "acme", "", 0); len(hits) != 0 {
		t.Fatalf("cross-workspace search: %+v", hits)
	}
	s.UpdateRecord(member, acme.ID, map[string]any{"name": "Renamed"})
	if hits, _ := s.Search(member, "acme", "record", 0); len(hits) != 0 {
		t.Fatalf("stale index after rename: %+v", hits)
	}
	s.DeleteRecord(member, acme.ID)
	if hits, _ := s.Search(member, "renamed", "", 0); len(hits) != 0 {
		t.Fatalf("index survived delete: %+v", hits)
	}
}

func TestRecordContext(t *testing.T) {
	s := supportDesk(t)
	mustObject(t, s, ObjectSpec{Slug: "customer", TitleAttr: "name", Attributes: []Attribute{{Slug: "name", Type: TypeText}}})
	s.DefineAttribute(sys, "ticket", Attribute{Slug: "customer", Type: TypeRecord, Config: AttrConfig{Target: "customer", Inverse: "tickets"}})
	cus := rec(t, s, "customer", map[string]any{"name": "Acme"})
	tk := rec(t, s, "ticket", map[string]any{"subject": "Login broken", "customer": cus.ID})
	s.CreateNote(member, NoteInput{Record: tk.ID, Title: "Repro", Body: "Happens on Safari"})
	s.CreateNote(member, NoteInput{Title: "Incident 42", Body: "Root cause for " + tk.ID})

	c, err := s.Context(member, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Related) != 1 || c.Related[0].Records[0].Title != "Acme" {
		t.Fatalf("related: %+v", c.Related)
	}
	if len(c.Notes) != 1 || len(c.MentionedIn) != 1 || c.MentionedIn[0].Title != "Incident 42" {
		t.Fatalf("notes %v mentioned %v", c.Notes, c.MentionedIn)
	}
	if len(c.Transitions) == 0 || c.Transitions[0].Key != "start" {
		t.Fatalf("transitions: %+v", c.Transitions)
	}
	if len(c.Activity) == 0 || c.Activity[0].Kind != "note.added" {
		t.Fatalf("activity: %+v", c.Activity)
	}
	// Customer's own context: the ticket shows as related (via inverse), not again as a backlink.
	cc, _ := s.Context(member, cus.ID)
	if len(cc.Related) != 1 || len(cc.Backlinks) != 0 {
		t.Fatalf("customer context related=%v backlinks=%v", cc.Related, cc.Backlinks)
	}
}
