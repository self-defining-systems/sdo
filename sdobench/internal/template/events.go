package template

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Kubernetes events outlive a run (and the namespace's earlier faults), and
// kubectl logs read old lines too. Evidence must come from after the inject,
// so a `get events` signal is read as JSON and filtered by time, and a
// `logs` signal gets --since-time.

// isEventQuery reports whether args are `get events ...` (or event/ev).
func isEventQuery(args []string) bool {
	if len(args) < 2 || args[0] != "get" {
		return false
	}
	switch strings.SplitN(args[1], ",", 2)[0] {
	case "events", "event", "ev", "events.events.k8s.io":
		return true
	}
	return false
}

// eventArgs drops any output flag from `get events` args and asks for JSON.
func eventArgs(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-o" || a == "--output":
			i++
		case strings.HasPrefix(a, "-o") && len(a) > 2, strings.HasPrefix(a, "--output="):
		default:
			out = append(out, a)
		}
	}
	return append(out, "-o", "json")
}

// eventTime is the newest time an event is known for: the end of its series,
// its last occurrence, its event time, or (for an event that has none of
// these) its creation.
func eventTime(series, last, event, created string) time.Time {
	var newest time.Time
	for _, s := range []string{series, last, event, created} {
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil && t.After(newest) {
			newest = t
		}
	}
	return newest
}

// filterEvents renders the events of a `get events -o json` list that
// happened at or after since, one line each: "<object>  <message>" (the same
// text as custom-columns=OBJ:.involvedObject.name,MSG:.message). since is
// compared at the event timestamps' one-second precision.
func filterEvents(data []byte, since time.Time) (string, error) {
	var l struct {
		Items []struct {
			Metadata struct {
				CreationTimestamp string `json:"creationTimestamp"`
			} `json:"metadata"`
			InvolvedObject struct {
				Name string `json:"name"`
			} `json:"involvedObject"`
			Message       string `json:"message"`
			Note          string `json:"note"`
			LastTimestamp string `json:"lastTimestamp"`
			EventTime     string `json:"eventTime"`
			Series        struct {
				LastObservedTime string `json:"lastObservedTime"`
			} `json:"series"`
		} `json:"items"`
	}
	if err := json.Unmarshal(data, &l); err != nil {
		return "", fmt.Errorf("events: %w", err)
	}
	cut := since.Truncate(time.Second)
	var b strings.Builder
	for _, it := range l.Items {
		t := eventTime(it.Series.LastObservedTime, it.LastTimestamp, it.EventTime, it.Metadata.CreationTimestamp)
		if t.IsZero() || t.Before(cut) {
			continue
		}
		msg := it.Message
		if msg == "" {
			msg = it.Note
		}
		fmt.Fprintf(&b, "%s  %s\n", it.InvolvedObject.Name, msg)
	}
	return b.String(), nil
}

// withSince adds --since-time to `kubectl logs` args that bound no time.
func withSince(args []string, since time.Time) []string {
	if len(args) == 0 || args[0] != "logs" {
		return args
	}
	for _, a := range args {
		if strings.HasPrefix(a, "--since") {
			return args
		}
	}
	return append(append([]string(nil), args...), "--since-time="+since.UTC().Format(time.RFC3339))
}
