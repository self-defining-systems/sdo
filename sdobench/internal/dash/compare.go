package dash

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/bench"
	"github.com/self-defining-systems/sdo/sdobench/internal/benchview"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
)

type cmpKey struct {
	fault string
	pos   int
}

type cmpRun struct {
	row RunRow
	rec *run.Record
}

// compare puts experiments side by side on the faults (and operator
// positions) they share, with deltas against the first. Grades are the
// experiments' own graded cells; nothing is graded here.
func (s *Server) compare(xs []*bench.Experiment) (Comparison, error) {
	c := Comparison{Schema: SchemaVersion, Warnings: []string{}, Columns: []string{}, Rows: []CompareRow{},
		Summary: []CompareSum{}, OnlyIn: []KV{}}
	byExp := make([]map[cmpKey][]cmpRun, len(xs))
	grades := make([]graded, len(xs))
	colSeen := map[string]bool{}
	for i, x := range xs {
		c.Experiments = append(c.Experiments, x.Name)
		if i > 0 {
			if err := bench.Compatible(xs[0], x); err != nil {
				c.Warnings = append(c.Warnings, err.Error())
			}
		}
		grades[i] = s.readGraded(x)
		if !grades[i].info.Present {
			c.Warnings = append(c.Warnings, x.Name+": not graded (sdobench-bench results), grades are missing")
		} else if grades[i].info.RunsSince > 0 {
			c.Warnings = append(c.Warnings, fmt.Sprintf("%s: %d runs done since its grades", x.Name, grades[i].info.RunsSince))
		}
		if i > 0 && strings.Join(grades[i].info.With, ",") != strings.Join(grades[0].info.With, ",") {
			c.Warnings = append(c.Warnings, fmt.Sprintf("%s was graded against %v, %s against %v", x.Name, grades[i].info.With, xs[0].Name, grades[0].info.With))
		}
		byExp[i] = map[cmpKey][]cmpRun{}
		for _, rf := range sortedRuns(x) {
			if rf.Status != bench.StatusDone {
				continue
			}
			row, rec, _ := s.row(x, rf, grades[i])
			if rec == nil || !rec.Valid {
				continue
			}
			k := cmpKey{rec.Fault, rf.Position}
			byExp[i][k] = append(byExp[i][k], cmpRun{row, rec})
			keys := make([]string, 0, len(row.Summary))
			for key := range row.Summary {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				if !colSeen[key] {
					colSeen[key] = true
					c.Columns = append(c.Columns, key)
				}
			}
		}
	}
	all := map[cmpKey]bool{}
	for _, m := range byExp {
		for k := range m {
			all[k] = true
		}
	}
	keys := make([]cmpKey, 0, len(all))
	for k := range all {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].fault != keys[j].fault {
			return keys[i].fault < keys[j].fault
		}
		return keys[i].pos < keys[j].pos
	})
	sums := make([]CompareSum, len(xs))
	dbad := make([][]float64, len(xs))
	for _, k := range keys {
		var have []string
		for i, m := range byExp {
			if len(m[k]) > 0 {
				have = append(have, xs[i].Name)
			}
		}
		if len(have) < len(xs) {
			c.OnlyIn = append(c.OnlyIn, KV{fmt.Sprintf("%s r%d", k.fault, k.pos), strings.Join(have, ", ")})
			continue
		}
		row := CompareRow{Fault: k.fault, Position: k.pos}
		for i := range xs {
			row.Cells = append(row.Cells, compareCell(byExp[i][k], grades[i], c.Columns))
		}
		base := row.Cells[0]
		for i := 1; i < len(xs); i++ {
			cell := &row.Cells[i]
			if cell.Bad != nil && base.Bad != nil {
				cell.DBad = f64(*cell.Bad - *base.Bad)
				dbad[i] = append(dbad[i], *cell.DBad)
			}
			if cell.RecoverySec != nil && base.RecoverySec != nil {
				cell.DRecovery = f64(*cell.RecoverySec - *base.RecoverySec)
			}
			if cell.Grade != "" && base.Grade != "" {
				cell.GradeChange = run.GradeChange(base.Grade, cell.Grade)
				switch cell.GradeChange {
				case "up":
					sums[i].Up++
				case "down":
					sums[i].Down++
				case "same":
					sums[i].Same++
				default:
					sums[i].Changed++
				}
			}
			sums[i].Compared++
		}
		c.Rows = append(c.Rows, row)
	}
	for i := 1; i < len(xs); i++ {
		sums[i].Experiment = xs[i].Name
		if len(dbad[i]) > 0 {
			sums[i].MeanDBad = f64(mean(dbad[i]))
		}
		c.Summary = append(c.Summary, sums[i])
	}
	return c, nil
}

func mean(xs []float64) float64 {
	t := 0.0
	for _, x := range xs {
		t += x
	}
	return t / float64(len(xs))
}

func compareCell(runs []cmpRun, g graded, cols []string) CompareCell {
	cell := CompareCell{Runs: len(runs), Summary: map[string]string{}}
	var bad, rec, ttd []float64
	grades := map[string]bool{}
	for _, r := range runs {
		if r.row.Bad != nil {
			bad = append(bad, *r.row.Bad)
		}
		if r.row.Recovered != nil && *r.row.Recovered {
			cell.Recovered++
			if r.row.RecoverySec != nil {
				rec = append(rec, *r.row.RecoverySec)
			}
		}
		if r.row.Detected == run.LifeYes || r.row.Detected == run.LifeNo {
			cell.DetectKnown++
			if r.row.Detected == run.LifeYes {
				cell.Detected++
				if r.row.DetectSec != nil {
					ttd = append(ttd, *r.row.DetectSec)
				}
			}
		}
		if r.row.Lost != nil {
			cell.Lost = max(cell.Lost, *r.row.Lost)
		}
		if r.row.Grade != "" {
			grades[r.row.Grade] = true
		}
	}
	if len(bad) > 0 {
		cell.Bad = f64(mean(bad))
	}
	if len(rec) > 0 {
		cell.RecoverySec = f64(mean(rec))
	}
	if len(ttd) > 0 {
		cell.TTD = f64(mean(ttd))
	}
	var gs []string
	for gr := range grades {
		gs = append(gs, gr)
	}
	sort.Strings(gs)
	cell.Grade = strings.Join(gs, " / ")
	for _, col := range cols {
		var vals []benchview.Cell
		for _, r := range runs {
			if v, ok := r.row.Summary[col]; ok {
				vals = append(vals, v)
			}
		}
		if len(vals) > 0 {
			cell.Summary[col] = aggregate(vals)
		}
	}
	return cell
}

// aggregate summarizes one summary key over runs: numbers by their mean,
// booleans as k/n true, strings by their most frequent values.
func aggregate(vals []benchview.Cell) string {
	var nums []float64
	trues, bools := 0, 0
	counts := map[string]int{}
	for _, v := range vals {
		switch {
		case v.Num != nil:
			nums = append(nums, *v.Num)
		case v.Bool != nil:
			bools++
			if *v.Bool {
				trues++
			}
		case v.Text != "":
			counts[v.Text]++
		}
	}
	switch {
	case len(nums) == len(vals):
		m := mean(nums)
		if len(nums) == 1 {
			return strconv.FormatFloat(m, 'f', -1, 64)
		}
		return "mean " + strconv.FormatFloat(m, 'f', 1, 64)
	case bools == len(vals):
		return fmt.Sprintf("%d/%d", trues, bools)
	}
	type kc struct {
		k string
		c int
	}
	var list []kc
	for k, n := range counts {
		list = append(list, kc{k, n})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].c > list[j].c || list[i].c == list[j].c && list[i].k < list[j].k })
	var parts []string
	for i, x := range list {
		if i == 3 {
			parts = append(parts, "…")
			break
		}
		if x.c > 1 {
			parts = append(parts, fmt.Sprintf("%s ×%d", x.k, x.c))
		} else {
			parts = append(parts, x.k)
		}
	}
	return strings.Join(parts, ", ")
}
