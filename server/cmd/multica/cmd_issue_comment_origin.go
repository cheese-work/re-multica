package main

// commentAuthorCell is the AUTHOR column of `issue comment list`: the author,
// plus how a person's comment was written when the server recorded it.
func commentAuthorCell(actors actorDisplayLookup, c map[string]any) string {
	cell := actors.actor(strVal(c, "author_type"), strVal(c, "author_id"))
	if source := strVal(c, "actor_source"); source != "" {
		cell += " (via " + source + ")"
	}
	return cell
}
