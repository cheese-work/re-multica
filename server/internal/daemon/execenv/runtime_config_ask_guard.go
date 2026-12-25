package execenv

import "strings"

// writeDecideYourself follows the question card guidance: a choice the agent's
// instructions already leave to it is not one to put to a person.
func writeDecideYourself(b *strings.Builder) {
	b.WriteString("What your instructions already let you decide, such as a merge after review or the next step, is not a card: decide, do it, and say what you chose.\n\n")
}
