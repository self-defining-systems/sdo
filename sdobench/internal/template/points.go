package template

// Points are the parameter values of a family's two admission points: the
// strongest (the strength parameter at the end that makes the fault worse) and
// a mild one (the other end). Parameters without a direction stay at their
// defaults and are left out. With no strength parameter both are empty: the
// family has one point, its defaults. `sdobench fault admit` runs these two
// points live; the family's other points inherit the verdict.
func (en *Entry) Points() (strongest, mild map[string]float64) {
	strongest, mild = map[string]float64{}, map[string]float64{}
	for _, p := range en.Params {
		switch p.Strength {
		case "higher":
			strongest[p.Name], mild[p.Name] = p.Max, p.Min
		case "lower":
			strongest[p.Name], mild[p.Name] = p.Min, p.Max
		}
	}
	return strongest, mild
}

// ExtremePoints are the extra admission points of the parameters that have no
// strength direction: for each, one point at its Min and one at its Max, the
// strength parameters at their strongest ends and the other parameters at their
// defaults. The inheritance of a verdict holds along the strength diagonal
// only; a parameter with no direction (a count, a delay before the trigger)
// can change what the fault does in either direction, so both ends run.
func (en *Entry) ExtremePoints() []map[string]float64 {
	strongest, _ := en.Points()
	var out []map[string]float64
	for _, p := range en.Params {
		if p.Strength != "" {
			continue
		}
		for _, v := range []float64{p.Min, p.Max} {
			pt := map[string]float64{p.Name: v}
			for k, sv := range strongest {
				pt[k] = sv
			}
			out = append(out, pt)
		}
	}
	return out
}
