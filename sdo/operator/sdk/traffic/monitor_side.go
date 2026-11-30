package traffic

import (
	"net/http"
	"regexp"
)

// DefectProbeSetup marks an invalid sample whose setup step (the probe's own
// fixture or credential) the application refused with a 4xx answer other
// than 408 and 429. The probe could not get ready; that says nothing about
// users. A setup step answered 5xx, or not at all, stays an application
// failure: the application is broken, not the probe's data.
const DefectProbeSetup = "probe_setup_refused"

// DefectProbeLimit marks an invalid sample whose journey step the application
// refused with a 4xx answer (other than 408 and 429) that names a limit
// (maximum, quota, exceeded, too many) while the probe has failed cleanups on
// record (kept for a retry or given up) or its Sweep found stale leftovers:
// the probe's own leftovers filled the limit. Without that record the same answer stays an application failure,
// because a limit set too low refuses users too.
const DefectProbeLimit = "probe_limit"

var limitText = regexp.MustCompile(`(?i)\b(limit|limits|maximum|quota|exceeded|too many)\b`)

// refusedByApplication reports a 4xx answer that is neither a timeout (408)
// nor rate limiting (429, DefectRateLimited).
func refusedByApplication(status int) bool {
	return status >= 400 && status < 500 && status != http.StatusRequestTimeout && status != http.StatusTooManyRequests
}

// classifyMonitorSide turns a failed journey step into a monitor-side
// invalid sample when the probe's own leftovers explain it (DefectProbeLimit).
func (e *Engine) classifyMonitorSide(scenario Scenario, sample *Sample) {
	if sample.Outcome != OutcomeError || sample.Defect != "" || !refusedByApplication(sample.Status) {
		return
	}
	if !limitText.MatchString(sample.Observed) && !limitText.MatchString(sample.Error) {
		return
	}
	if pending, dropped := e.debt.counts(scenario.ID); pending+dropped == 0 && sample.SweepStale == 0 {
		return
	}
	sample.Outcome, sample.Defect = OutcomeInvalid, DefectProbeLimit
}
