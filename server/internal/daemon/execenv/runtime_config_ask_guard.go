package execenv

import "strings"

// writeDecideYourself follows the question card guidance: a choice the agent's
// instructions already leave to it is not one to put to a person.
func writeDecideYourself(b *strings.Builder) {
	b.WriteString("What your instructions already let you decide, such as a merge after review or the next step, is not a card: decide, do it, and say what you chose.\n\n")
	b.WriteString("A workspace may mute a mention of a person in a comment, whatever `## Mentions` says; a question card with its `gate` still reaches them.\n\n")
}

// askPersonRoute is how to reach a person who has to act: a workspace's ask
// guard can mute a plain mention, so a card wherever the brief teaches one.
func askPersonRoute(ctx TaskContextForEnv) string {
	if askQuestionsInBrief(ctx) {
		return "with a question card (`multica issue question ask`), since a workspace may mute a plain mention"
	}
	return "by mention or question"
}
