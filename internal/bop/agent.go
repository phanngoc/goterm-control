package bop

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ngocp/goterm-control/internal/mcpserver"
)

// AI Agent Engine: the platform as MCP tools.
//
// An agent has no back door. Every tool calls the same Store methods a
// member's request does — same validation, same workflow guards, same
// workspace scope — as an Actor of kind "agent", so the timeline shows which
// changes an agent made. There are no delete tools: destroying data is a
// person's decision. There is no dispatch: it bypasses workflow guards.

// AgentInstructions travel with the MCP server (the initialize result), so
// the guidance reaches every agent that has the tools without costing a line
// in the skills index of every prompt.
const AgentInstructions = `Your workspace runs on the Business Object Platform: an admin defined its
**objects** (Customer, Ticket, Release…), the **workflows** that govern their
status, the **lists** (pipelines, campaigns) records take part in, and the
**pipelines** that ship work to infrastructure. You act on it through the
'bomclaw-business' tools, with the same rules as any member — you have no back
door, and everything you change is shown on the record's timeline as you.

## How to work

1. **'bop_schema' first** when you do not know the model: which objects exist,
   their attributes (slugs, types, options), which statuses a workflow owns.
2. **Find** with 'bop_query' (filters, sort) or 'bop_search' (free text).
3. **'bop_context' before acting on a record.** It has the related records,
   the notes, what was done recently and which transitions you may run.
4. **Act**:
   - values → 'bop_update' ('null' clears one);
   - status → **only** 'bop_transition'. Never try to set a workflow's status
     with 'bop_update'; it is refused. If a transition needs fields, pass them
     in 'input'; 'available: true' shows what each transition still needs.
   - a record joins a process → 'bop_list'.
5. **Explain with a note.** After a non-trivial change, 'bop_note' on the
   record says why — the next person (or agent) reads it in the context.
   Mention another record by writing its 'rec_…' id in the body.
6. **Shipping.** Some transitions (e.g. 'approve' on a Release) start a
   pipeline that deploys to real infrastructure. Follow it with 'bop_runs'
   ('record', then 'run' for job logs). Report the outcome from the run, not
   from hope: a run is done when its status is 'success' or 'failure'.

## Records, rooms and tasks

Business records and the workspace's rooms are linked both ways.

- A task you are given may end with "Việc này gắn với record … ('rec_…')":
  the work is about that record. Read it with 'bop_context' first, and when
  you are done, update it ('bop_update' / 'bop_transition') and leave a
  'bop_note' with the outcome. Finishing the task is also seen by the
  platform: rules may move the record on when your task completes, so put
  the outcome in your task result too.
- A message in a room may carry a card "📇 Deal · Acme ('rec_…')": that id is
  the record being talked about.
- 'bop_context' lists a record's **links**: its rooms, the tasks about it
  (with their last state) and messages about it. 'bop_linked' goes the other
  way: the records of a room ('ch_…' id). When you work in a project room,
  that is the business data the room is about.
- When you start work about a record yourself (a task, a message), link it
  with 'bop_links' so people opening the record find it.
- **Automation rules** (in 'bop_schema') may post in rooms and hand tasks to
  agents when records change. A message or task from author "bop" came from
  a rule; the record it names is the reason.

## Rules

- A refused call ('forbidden', 'invalid', 'conflict') is an answer: read it,
  do not retry the same thing. 'forbidden' on a transition means a guard says
  it is a person's call — say so and stop.
- There is no delete tool. If something should be deleted, say so to a person.
- Do not invent attribute slugs or option values: take them from 'bop_schema'.`

// ActorFor resolves who is calling for one tool call. The workspace argument
// is what the agent passed, possibly empty.
type ActorFor func(workspace string) (Actor, error)

var workspaceArg = map[string]any{
	"type":        "string",
	"description": "Workspace id. Only needed when you belong to more than one.",
}

func schema(props map[string]any, required ...string) map[string]any {
	props["workspace"] = workspaceArg
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func asJSON(v any) (string, error) {
	b, err := json.MarshalIndent(v, "", " ")
	return string(b), err
}

// AgentTools are the tools `bomclaw mcp bop` serves.
func AgentTools(s *Store, actor ActorFor) []mcpserver.Tool {
	tool := func(name, desc string, sch map[string]any, run func(a Actor, raw json.RawMessage) (any, error)) mcpserver.Tool {
		return mcpserver.Tool{Name: name, Description: desc, Schema: sch,
			Run: func(_ context.Context, raw json.RawMessage) (string, error) {
				var w struct {
					Workspace string `json:"workspace"`
				}
				_ = json.Unmarshal(raw, &w)
				a, err := actor(w.Workspace)
				if err != nil {
					return "", err
				}
				out, err := run(a, raw)
				if err != nil {
					return "", err
				}
				return asJSON(out)
			}}
	}
	obj := func(desc string) map[string]any { return map[string]any{"type": "object", "description": desc} }
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }

	return []mcpserver.Tool{
		tool("bop_schema",
			"The business model of your workspace: objects and their attributes (types, options, which are required, "+
				"which a workflow owns), workflows (states, transitions, guards), lists, pipelines and saved views. Call it first.",
			schema(map[string]any{}),
			func(a Actor, _ json.RawMessage) (any, error) { return s.Schema(a) }),

		tool("bop_query",
			`Find records with a JSON query: {"object":"ticket","filter":{"and":[{"attr":"status","op":"category","value":"todo"},`+
				`{"attr":"customer.name","op":"contains","value":"acme"}]},"sort":[{"attr":"priority"}],"limit":20}. `+
				"Ops: eq neq contains starts_with gt gte lt lte in nin is_empty not_empty category. Use \"list\" instead of "+
				"\"object\" to query a list; its values are entry.<attr>.",
			schema(map[string]any{"query": obj("The query")}, "query"),
			func(a Actor, raw json.RawMessage) (any, error) {
				var p struct{ Query Query }
				if err := json.Unmarshal(raw, &p); err != nil {
					return nil, invalid("%v", err)
				}
				if p.Query.Limit == 0 {
					p.Query.Limit = 20
				}
				return s.Query(a, p.Query)
			}),

		tool("bop_context",
			"Everything known about one record: its values, related records, records pointing at it, the lists it is in, "+
				"notes on it and notes mentioning it, the transitions you can run next, and recent activity. Read it before acting on a record.",
			schema(map[string]any{"record": str("Record id (rec_…)")}, "record"),
			func(a Actor, raw json.RawMessage) (any, error) {
				var p struct{ Record string }
				json.Unmarshal(raw, &p)
				return s.Context(a, p.Record)
			}),

		tool("bop_search", "Full-text search over records and notes (accents optional).",
			schema(map[string]any{"q": str("Words to find"), "kind": str("record or note; empty for both")}, "q"),
			func(a Actor, raw json.RawMessage) (any, error) {
				var p struct{ Q, Kind string }
				json.Unmarshal(raw, &p)
				return s.Search(a, p.Q, p.Kind, 20)
			}),

		tool("bop_create", "Create a record. values maps attribute slugs to values; a workflow's status starts at its initial state.",
			schema(map[string]any{"object": str("Object slug"), "values": obj("attribute → value")}, "object", "values"),
			func(a Actor, raw json.RawMessage) (any, error) {
				var p struct {
					Object string
					Values map[string]any
				}
				json.Unmarshal(raw, &p)
				return s.CreateRecord(a, p.Object, p.Values)
			}),

		tool("bop_update",
			"Change some values of a record; null clears one. A status owned by a workflow cannot be set here — use bop_transition.",
			schema(map[string]any{"record": str("Record id"), "values": obj("attribute → value")}, "record", "values"),
			func(a Actor, raw json.RawMessage) (any, error) {
				var p struct {
					Record string
					Values map[string]any
				}
				json.Unmarshal(raw, &p)
				return s.UpdateRecord(a, p.Record, p.Values)
			}),

		tool("bop_transition",
			"Move a record through its workflow. With available=true, only lists the transitions you may run now (and what "+
				"each still needs). A transition may start a pipeline that ships to infrastructure; follow it with bop_runs.",
			schema(map[string]any{
				"record":     str("Record id"),
				"transition": str("Transition key"),
				"input":      obj("Values for the transition's fields"),
				"available":  map[string]any{"type": "boolean"},
			}, "record"),
			func(a Actor, raw json.RawMessage) (any, error) {
				var p struct {
					Record, Transition string
					Input              map[string]any
					Available          bool
				}
				json.Unmarshal(raw, &p)
				if p.Available || p.Transition == "" {
					return s.AvailableTransitions(a, p.Record)
				}
				return s.Transition(a, TransitionRequest{Record: p.Record, Transition: p.Transition, Input: p.Input})
			}),

		tool("bop_note",
			"Write a markdown note: on a record (record), or a standalone page (parent for the page tree). Pass note to edit one, "+
				"with base_version from when you read it. A rec_… id in the body links that record. Use notes for the why.",
			schema(map[string]any{
				"note": str("Note id to edit; omit to create"), "record": str("Record to attach to"),
				"parent": str("Parent page"), "title": str("Title"), "body": str("Markdown"),
				"base_version": map[string]any{"type": "integer"},
			}, "body"),
			func(a Actor, raw json.RawMessage) (any, error) {
				var p struct {
					Note string `json:"note"`
					NoteInput
				}
				json.Unmarshal(raw, &p)
				if p.Note != "" {
					return s.UpdateNote(a, p.Note, p.NoteInput)
				}
				return s.CreateNote(a, p.NoteInput)
			}),

		tool("bop_list", "Put a record in a list (list + record), or change an entry's list values (entry).",
			schema(map[string]any{
				"list": str("List slug"), "record": str("Record id"), "entry": str("Entry id to update"),
				"values": obj("list attribute → value"),
			}),
			func(a Actor, raw json.RawMessage) (any, error) {
				var p struct {
					List, Record, Entry string
					Values              map[string]any
				}
				json.Unmarshal(raw, &p)
				if p.Entry != "" {
					return s.UpdateEntry(a, p.Entry, p.Values)
				}
				if p.List == "" || p.Record == "" {
					return nil, invalid("give list and record to add, or entry to update")
				}
				return s.AddToList(a, p.List, p.Record, p.Values)
			}),

		tool("bop_links", "A record's links to rooms, tasks and messages. Pass add or remove ({kind: room|task|message, ref: its id}) to change them; the list comes back either way.",
			schema(map[string]any{"record": str("Record id"),
				"add":    map[string]any{"type": "object", "description": "{kind, ref} to link"},
				"remove": map[string]any{"type": "object", "description": "{kind, ref} to unlink"},
			}, "record"),
			func(a Actor, raw json.RawMessage) (any, error) {
				var p struct {
					Record      string
					Add, Remove *struct{ Kind, Ref string }
				}
				json.Unmarshal(raw, &p)
				if p.Add != nil {
					if err := s.AddLink(a, p.Record, p.Add.Kind, p.Add.Ref, ""); err != nil {
						return nil, err
					}
				}
				if p.Remove != nil {
					if err := s.RemoveLink(a, p.Record, p.Remove.Kind, p.Remove.Ref); err != nil {
						return nil, err
					}
				}
				return s.Links(a, p.Record)
			}),

		tool("bop_linked", "The records linked to a room (kind room, ref the 'ch_…' id), a task or a message — e.g. the business data a project room is about.",
			schema(map[string]any{"kind": str("room, task or message (default room)"), "ref": str("The room, task or message id")}, "ref"),
			func(a Actor, raw json.RawMessage) (any, error) {
				var p struct{ Kind, Ref string }
				json.Unmarshal(raw, &p)
				if p.Kind == "" {
					p.Kind = LinkRoom
				}
				return s.LinkedRecords(a, p.Kind, p.Ref, 100)
			}),

		tool("bop_runs", "Pipeline runs: of a record (record), or one run with its jobs' status, outputs and logs (run).",
			schema(map[string]any{"record": str("Record id"), "run": str("Run id")}),
			func(a Actor, raw json.RawMessage) (any, error) {
				var p struct{ Record, Run string }
				json.Unmarshal(raw, &p)
				if p.Run != "" {
					return s.Run(a, p.Run)
				}
				return s.Runs(a, p.Record, 20)
			}),
	}
}

// SchemaInfo is the whole business model of a workspace.
type SchemaInfo struct {
	Objects   []Object   `json:"objects"`
	Workflows []Workflow `json:"workflows,omitempty"`
	Lists     []List     `json:"lists,omitempty"`
	Pipelines []Pipeline `json:"pipelines,omitempty"`
	Views     []View     `json:"views,omitempty"`
	Rules     []Rule     `json:"rules,omitempty"`
	Runners   []string   `json:"runners,omitempty"`
}

// Schema returns the workspace's whole business model.
func (s *Store) Schema(a Actor) (*SchemaInfo, error) {
	var out SchemaInfo
	var err error
	if out.Objects, err = s.Objects(a); err != nil {
		return nil, err
	}
	if out.Workflows, err = s.Workflows(a); err != nil {
		return nil, err
	}
	if out.Lists, err = s.Lists(a); err != nil {
		return nil, err
	}
	if out.Pipelines, err = s.Pipelines(a); err != nil {
		return nil, err
	}
	if out.Views, err = s.Views(a); err != nil {
		return nil, err
	}
	if out.Rules, err = s.Rules(a); err != nil {
		return nil, err
	}
	out.Runners = Runners()
	return &out, nil
}

// MemberLookup answers which workspaces a member belongs to, with roles.
// coord.DB satisfies it through a small adapter in the caller.
type MemberLookup func(kind, id string) (map[string]string, error)

// AgentActor builds the ActorFor of an agent: its workspace is the one it
// belongs to, or the one it names among several.
func AgentActor(agentID string, lookup MemberLookup) ActorFor {
	return func(workspace string) (Actor, error) {
		if strings.TrimSpace(agentID) == "" {
			return Actor{}, fmt.Errorf("%w: no BOMCLAW_AGENT_ID — the business tools run inside an agent turn", ErrForbidden)
		}
		roles, err := lookup("agent", agentID)
		if err != nil {
			return Actor{}, err
		}
		if workspace == "" {
			switch len(roles) {
			case 0:
				return Actor{}, fmt.Errorf("%w: agent %s is in no workspace (bomclaw workspace add-agent)", ErrForbidden, agentID)
			case 1:
				for ws := range roles {
					workspace = ws
				}
			default:
				names := make([]string, 0, len(roles))
				for ws := range roles {
					names = append(names, ws)
				}
				return Actor{}, invalid("you are in several workspaces (%s); pass workspace", strings.Join(names, ", "))
			}
		}
		role, ok := roles[workspace]
		if !ok {
			return Actor{}, fmt.Errorf("%w: agent %s is not in workspace %s", ErrForbidden, agentID, workspace)
		}
		return Actor{Workspace: workspace, Kind: "agent", ID: agentID, Role: role}, nil
	}
}
