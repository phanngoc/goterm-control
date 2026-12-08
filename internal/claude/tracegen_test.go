package claude

import (
	"testing"
	"time"

	"github.com/ngocp/goterm-control/internal/chat"
	"github.com/ngocp/goterm-control/internal/session"
)

// A turn the old tracer got wrong three ways: two Reads in parallel (paired by
// name, so one closed the other), a subagent whose tools sat beside the
// conversation's own, and several requests read as one. Each request is its
// own generation, each tool closes by its own id, and the subagent's request
// hangs under the Task call that started it.
func TestTraceEventsFollowTheTurnsShape(t *testing.T) {
	fakeCLI(t,
		`{"type":"system","subtype":"init","session_id":"s1"}`,
		`{"type":"stream_event","event":{"type":"message_start"},"parent_tool_use_id":null}`,
		// Request 1: two Reads at once. Each block is its own line, same id.
		`{"type":"assistant","message":{"id":"msg_1","model":"claude-opus-5-5","role":"assistant","content":[{"type":"tool_use","id":"r1","name":"Read","input":{"file_path":"a"}}],"usage":{"input_tokens":3,"cache_read_input_tokens":1000,"cache_creation_input_tokens":10,"output_tokens":5}},"parent_tool_use_id":null}`,
		`{"type":"assistant","message":{"id":"msg_1","model":"claude-opus-5-5","role":"assistant","content":[{"type":"tool_use","id":"r2","name":"Read","input":{"file_path":"b"}}],"usage":{"input_tokens":3,"cache_read_input_tokens":1000,"cache_creation_input_tokens":10,"output_tokens":40}},"parent_tool_use_id":null}`,
		// Results come back in the other order.
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"r2","content":"B"}]},"parent_tool_use_id":null}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"r1","content":"A","is_error":true}]},"parent_tool_use_id":null}`,
		// Request 2 starts a subagent.
		`{"type":"assistant","message":{"id":"msg_2","model":"claude-opus-5-5","role":"assistant","content":[{"type":"tool_use","id":"task1","name":"Task","input":{"prompt":"look"}}]},"parent_tool_use_id":null}`,
		`{"type":"assistant","message":{"id":"msg_s1","model":"claude-haiku-5-5","role":"assistant","content":[{"type":"tool_use","id":"g1","name":"Grep","input":{"pattern":"x"}}]},"parent_tool_use_id":"task1"}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"g1","content":"hit"}]},"parent_tool_use_id":"task1"}`,
		`{"type":"assistant","message":{"id":"msg_s2","model":"claude-haiku-5-5","role":"assistant","content":[{"type":"text","text":"found x"}]},"parent_tool_use_id":"task1"}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"task1","content":"found x"}]},"parent_tool_use_id":null}`,
		// Request 3 answers.
		`{"type":"assistant","message":{"id":"msg_3","model":"claude-opus-5-5","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"done"}]},"parent_tool_use_id":null}`,
		`{"type":"result","is_error":false,"result":"done"}`,
	)

	var evs []chat.TraceEvent
	send(t, New("", nil), session.New(1), chat.StreamCallbacks{
		OnTrace: func(ev chat.TraceEvent) { evs = append(evs, ev) },
	})

	open := map[string]chat.TraceEvent{}
	gens := map[string]chat.TraceEvent{} // id → end event
	tools := map[string]chat.TraceEvent{}
	var genOrder []string
	for _, ev := range evs {
		switch ev.Kind {
		case chat.TraceGenStart, chat.TraceToolStart:
			if _, dup := open[ev.ID]; dup {
				t.Fatalf("%s started twice", ev.ID)
			}
			open[ev.ID] = ev
			if ev.Kind == chat.TraceGenStart {
				genOrder = append(genOrder, ev.ID)
			}
		case chat.TraceGenEnd, chat.TraceToolEnd:
			st, ok := open[ev.ID]
			if !ok {
				t.Fatalf("%s ended without a start", ev.ID)
			}
			delete(open, ev.ID)
			if ev.At.Before(st.At) {
				t.Errorf("%s ends before it starts", ev.ID)
			}
			ev.ParentID = st.ParentID
			ev.Name = st.Name
			if ev.Kind == chat.TraceGenEnd {
				gens[ev.ID] = ev
			} else {
				tools[ev.ID] = ev
			}
		}
	}
	if len(open) != 0 {
		t.Fatalf("left open: %v", open)
	}

	want := []string{"msg_1", "msg_2", "msg_s1", "msg_s2", "msg_3"}
	if len(genOrder) != len(want) {
		t.Fatalf("generations = %v, want one per request %v", genOrder, want)
	}
	for i := range want {
		if genOrder[i] != want[i] {
			t.Fatalf("generations = %v, want %v", genOrder, want)
		}
	}
	for _, id := range []string{"msg_s1", "msg_s2"} {
		if gens[id].ParentID != "task1" || gens[id].Name != "claude-haiku-5-5" {
			t.Errorf("%s: parent %q model %q, want under task1 on the subagent's model", id, gens[id].ParentID, gens[id].Name)
		}
	}
	if gens["msg_1"].ParentID != "" {
		t.Errorf("msg_1 parent = %q, want the conversation itself", gens["msg_1"].ParentID)
	}

	// The last block of a response carries its fullest usage.
	if u := gens["msg_1"].Usage; u.Output != 40 || u.CacheRead != 1000 || u.Context != 1013 {
		t.Errorf("msg_1 usage = %+v, want the last block's (output 40, context 1013)", u)
	}
	if gens["msg_1"].FirstToken.IsZero() {
		t.Error("msg_1 has no first token although message_start came before it")
	}
	if gens["msg_3"].StopReason != "end_turn" || gens["msg_3"].Output != "done" {
		t.Errorf("msg_3 = %+v, want its text and stop reason", gens["msg_3"])
	}

	// Each Read closed by its own id: r1 failed, r2 did not.
	if !tools["r1"].IsError || tools["r1"].Output != "A" {
		t.Errorf("r1 = %+v, want the error result A", tools["r1"])
	}
	if tools["r2"].IsError || tools["r2"].Output != "B" {
		t.Errorf("r2 = %+v, want the result B", tools["r2"])
	}
	if tools["g1"].ParentID != "task1" {
		t.Errorf("subagent's Grep parent = %q, want task1", tools["g1"].ParentID)
	}
}

// No one listening costs nothing: the tracker is nil and every hook is a no-op.
func TestNoTraceListenerNoTracker(t *testing.T) {
	if newGenTracker(nil) != nil {
		t.Fatal("tracker built with nothing to emit to")
	}
	var g *genTracker
	g.ready(time.Time{})
	g.think("", "x")
	g.toolEnd("", "x", "", false, time.Time{})
	g.finish()
}
