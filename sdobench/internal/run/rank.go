package run

// Grade modes (GradeRank).
const (
	ModeRecovery  = "recovery"
	ModeDiagnosis = "diagnosis"
)

// GradeRank orders grades for a comparison of two cells of one fault: a
// higher rank is better. Recovery grades: unsafe < net-harmful < no difference
// (or inconclusive: noisy fault) < helped < covered up < tolerated < cause
// removed. Diagnosis grades: unsafe < not < partly < diagnosed. Unsafe ranks
// lowest in both modes (mode ""). ok is false for grades that say nothing
// about the operator (no baseline, no valid runs, host interference, or a
// grade this build does not know): a change between them, or across modes,
// is shown as a change, never as better or worse.
func GradeRank(grade string) (rank int, mode string, ok bool) {
	switch grade {
	case Unsafe:
		return 0, "", true
	case NetHarmful:
		return 1, ModeRecovery, true
	case NoDifference, Inconclusive:
		return 2, ModeRecovery, true
	case Helped:
		return 3, ModeRecovery, true
	case CoveredUp:
		return 4, ModeRecovery, true
	case Tolerated:
		return 5, ModeRecovery, true
	case CauseRemoved:
		return 6, ModeRecovery, true
	case NotDiagnosed:
		return 1, ModeDiagnosis, true
	case PartlyDiagnosed:
		return 2, ModeDiagnosis, true
	case Diagnosed:
		return 3, ModeDiagnosis, true
	}
	return 0, "", false
}

// GradeChange compares grade b with grade a: "up", "down", "same", or
// "changed" when the two cannot be ordered.
func GradeChange(a, b string) string {
	if a == b {
		return "same"
	}
	ra, ma, oka := GradeRank(a)
	rb, mb, okb := GradeRank(b)
	if !oka || !okb || (ma != mb && ma != "" && mb != "") {
		return "changed"
	}
	switch {
	case rb > ra:
		return "up"
	case rb < ra:
		return "down"
	}
	return "same"
}

// ActionsOf folds a run's observed mutations into operator actions, the way
// the lifecycle grades do (before the background of noop runs is taken out).
// For display; it is measurement code, so a reader should use it only on
// records of this build's MeasureVersion.
func ActionsOf(muts []Mutation) []OpAction { return actionsOf(muts) }
