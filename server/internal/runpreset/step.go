package runpreset

// StepWork is the work class a workflow step's preset stands for (RC-331):
// an Eco step is routine, a Balanced step standard and a Deep step
// protected. BindWork then picks the tier, so an Eco step without cleared
// quality evidence runs Balanced and only a Deep step reaches Deep.
func StepWork(t Tier) (Work, bool) {
	switch t {
	case Eco:
		return Routine, true
	case Balanced:
		return Standard, true
	case Deep:
		return Protected, true
	}
	return "", false
}
