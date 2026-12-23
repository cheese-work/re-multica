package service

import "unicode/utf8"

// MaxHandoffNoteBytes caps the handoff note a caller attaches to an issue
// run: it is replayed into the prompt on every resume. Notes the server
// composes for wakeups and app decisions carry their own budgets.
const MaxHandoffNoteBytes = 4000

const handoffNoteOmission = "\n[… middle of the handoff note omitted to fit the size limit …]\n"

// BoundHandoffNote shortens an over-long note from the middle, on rune
// boundaries: a handoff opens with what was done and ends with the next step.
func BoundHandoffNote(note string) string {
	if len(note) <= MaxHandoffNoteBytes {
		return note
	}
	keep := MaxHandoffNoteBytes - len(handoffNoteOmission)
	head, tail := keep/2, len(note)-(keep-keep/2)
	for head > 0 && !utf8.RuneStart(note[head]) {
		head--
	}
	for tail < len(note) && !utf8.RuneStart(note[tail]) {
		tail++
	}
	return note[:head] + handoffNoteOmission + note[tail:]
}
