package chat

import (
	"strings"

	"github.com/ngocp/goterm-control/internal/plugins"
)

// PluginNote is what a turn of an existing conversation should add to its
// message because the plugins loaded now are not the ones the conversation's
// prompt describes (plugins.Kit.ChangedSince), and whether the turn, once it
// goes through, should be remembered as the conversation knowing this kit
// (plugins.Kit.Remember). Every backend writes the prompt once per
// conversation, so all three ask this.
//
// A new conversation needs no note: its prompt is written from this kit. A
// slash command gets none either and is not remembered, so the note goes with
// the next turn: text after it would change the command — "/goal clear" would
// become a goal whose condition is the note, and a /goal condition is the
// whole line the judge reads.
func PluginNote(kit *plugins.Kit, conversation string, isNew bool, userText string) (note string, remember bool) {
	if isNew {
		return "", true
	}
	if strings.HasPrefix(strings.TrimSpace(userText), "/") {
		return "", false
	}
	return kit.ChangedSince(conversation), true
}
