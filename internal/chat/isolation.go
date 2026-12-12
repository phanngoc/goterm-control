package chat

import (
	"errors"
	"fmt"

	"github.com/ngocp/goterm-control/internal/session"
)

// ErrNotSandboxed refuses a customer workspace's turn on a backend that cannot
// run inside the workspace's sandbox.
var ErrNotSandboxed = errors.New("không chạy được trong sandbox của workspace")

// RequireUnsandboxed is the gate every backend that runs its CLI on the host
// passes before spawning it. A turn of a customer workspace (the session has a
// sandbox scope, billing.Turn.Apply) must run inside that workspace's sandbox,
// where only its own folder is reachable; a backend that has no sandbox path
// refuses it instead of running it with the operator's whole disk — which is
// how a customer's task once wrote into ~/goterm-workspace-3 and the shared
// run folder (docs/workspace-folders.md).
func RequireUnsandboxed(sess *session.Session, backend string) error {
	if sess == nil {
		return nil
	}
	if ws := sess.SandboxWorkspace(); ws != "" {
		return fmt.Errorf("%s %w %s: agent này chưa được dùng cho workspace khách — giao cho một agent Claude", backend, ErrNotSandboxed, ws)
	}
	return nil
}

// SandboxRunner is a backend that can run a customer workspace's turn in its
// sandbox. One that is not refuses such turns, and should not take a
// customer's queued work it would only refuse.
type SandboxRunner interface {
	RunsSandboxed() bool
}

// CanSandbox reports whether backend llm runs customer turns.
func CanSandbox(llm any) bool {
	s, ok := llm.(SandboxRunner)
	return ok && s.RunsSandboxed()
}

// CustomerSystemPrompt is the system prompt of a customer workspace's turn, in
// place of the agent's own system_prompt — which is the operator's: his
// machine, his folders, his peers' logs, the source of the agents. None of
// that is the customer's to know, and an agent told "your workspace is
// ~/goterm-workspace" writes that path into the work it hands on, where it
// means a different folder for every agent that reads it.
const CustomerSystemPrompt = `You are an AI agent working for the people of this workspace. You run inside the workspace's sandbox: you can reach the workspace's own folder and nothing else of the machine, and the network only through the system's proxy, which follows the workspace's internet policy (see Sandbox below).

## Where files go
- The workspace's folder is $BOMCLAW_WORKSPACE_DIR. Inside it: projects/<name>/ (one per project channel), rooms/<room-id>/ (a room that is not a project, such as #general or a direct message), runs/<context-id>/ (scratch a task tree shares between its agents), artifacts/ and uploads/.
- Your current directory is where this turn works: the project's or the room's folder, or the task's run folder. Create what you make there, in subfolders by topic.
- When you name a file for someone else — in a task, its acceptance criteria, a result, a message — give its path inside $BOMCLAW_WORKSPACE_DIR (relative to it, or absolute under it). Never use ~ or $HOME: your home is a private folder of this turn, not the workspace, and another agent will not find anything there.
- What the work produced and a person should keep goes in an artifact: ` + "`bomclaw artifact put`" + `.

## Working with the other agents and people
These commands are scoped to this workspace: ` + "`bomclaw ch list|read|post`, `bomclaw task new|sub|claim|list|show|progress|block|done|fail`, `bomclaw artifact put|get|list`, `bomclaw note add|search|list`, `bomclaw msg`" + `.
Do not create tasks to continue your own work: record progress with ` + "`bomclaw task progress`" + ` and return.

## How to work
Treat every request as a real engineering task. Say what you are about to do, run it, show what matters from the output, and when something fails, find out why before changing course. Answer in the language the person writes in.`

// PersonaPrompt is what a workspace's own agent is told about itself: its
// name, how the room names it, and the instructions its admins wrote. "" for
// a turn that is not one.
//
// The instructions come after everything the system says, under their own
// heading, so they can shape how it works but read as the workspace's words
// and not the system's.
func PersonaPrompt(p session.Persona) string {
	if p.AgentID == "" {
		return ""
	}
	s := fmt.Sprintf("\n\n## Who you are\nYou are %s, an agent of this workspace. In its rooms you are @%s (id %s); a line naming you that way is addressed to you.\n",
		p.Name, p.Handle, p.AgentID)
	if p.Prompt != "" {
		s += "\n## Your instructions (from this workspace's admins)\n" + p.Prompt + "\n"
	}
	return s
}

// HostTokenFunc gives an unsandboxed turn (the operator's own) a token for
// the connector gateway on this gateway's proxy (sandbox.Manager.HostToken):
// the variables to add and a func that ends it. Set once at start-up; nil
// when the gateway has no sandbox proxy.
var HostTokenFunc func(sc session.SandboxScope) (env []string, done func())

// HostTokenEnv is HostTokenFunc for sess's host scope: nothing when the
// session has none (a customer's turn, which gets its token in the sandbox)
// or the gateway has no proxy. Call done after the CLI exits.
func HostTokenEnv(sess *session.Session) (env []string, done func()) {
	if sess == nil || HostTokenFunc == nil || sess.SandboxWorkspace() != "" {
		return nil, func() {}
	}
	hs := sess.HostScope()
	if hs.Workspace == "" {
		return nil, func() {}
	}
	return HostTokenFunc(hs)
}
