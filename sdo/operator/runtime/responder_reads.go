package runtime

import (
	"context"
	"encoding/json"
	"google.golang.org/protobuf/proto"
	"maps"
	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"slices"

	"sdo.dev/operator/sdk"
)

func concurrentRead(command string) bool {
	switch command {
	case "status", "detect", "diagnose", "menu", "source", "changes", "timeline", "map", "investigations", "metrics", "logs", "traces":
		return true
	}
	return false
}

// Reads pin execution state against mutations, then evaluate with private
// presentation/recording state. Only preparation and publication take mu; slow
// API reads never serialize unrelated observations. Registries are immutable
// after loadWorkingPrograms publishes a version.
func (l *ResponderLoop) handleRead(ctx context.Context, request ToolRequest) (response ToolResponse) {
	if request.Command == "investigations" {
		// A pure read of the board; it is not a loop call and records nothing.
		return ToolResponse{Command: request.Command, Text: l.Investigations.Text(), Summary: "investigator reports", RecoveryWithdrawn: l.recoveryWithdrawn()}
	}
	if request.Command == "detect" && request.WaitSeconds != 0 {
		return l.waitDetect(ctx, request)
	}
	l.operationMu.RLock()
	defer l.operationMu.RUnlock()
	read, response, prepared := l.readOnce(ctx, request)
	return l.publishRead(ctx, request, read, response, prepared)
}

// readOnce evaluates one read on a private copy of the loop. The caller holds
// operationMu for reading; prepared is false when program preparation failed.
func (l *ResponderLoop) readOnce(ctx context.Context, request ToolRequest) (read *ResponderLoop, response ToolResponse, prepared bool) {
	var prepareErr error
	l.locked(func() {
		l.startNotes()
		if request.Command == "menu" || request.Command == "diagnose" {
			prepareErr = l.loadWorkingPrograms(ctx, request.ProgramID)
		}
		read = &ResponderLoop{
			ExternalClues: l.ExternalClues, Request: l.Request, Programs: l.Programs, Provider: l.Provider, Detectors: l.Detectors,
			Executor: l.Executor, Traffic: l.Traffic, ReadView: l.ReadView, DiagnosisDeadline: l.DiagnosisDeadline,
			Now: l.Now, GitRead: l.GitRead, Trust: l.Trust, MenuConfig: l.MenuConfig, Playbooks: l.Playbooks, readCheckout: l.WorkingProgramRoot,
			IncidentStatus: l.IncidentStatus, RecoveryWaiting: l.RecoveryWaiting, CurrentEvidence: l.CurrentEvidence, MutationGate: l.MutationGate, IncidentSources: l.IncidentSources, Telemetry: l.Telemetry,
			ExternalReceipts: l.ExternalReceipts, applicationsLog: append([]RecordedPlanApplication(nil), l.applicationsLog...),
			CorpusSessionRoot: l.CorpusSessionRoot, sessionID: l.sessionID, MaxBatches: l.MaxBatches,
			batches: l.batches, loopOpen: l.loopOpen, applySeq: l.applySeq, continuation: l.continuation,
			findings: append([]sdk.Finding(nil), l.findings...), preApplyCaptured: l.preApplyCaptured, handoffKeys: l.handoffKeys,
			archivedApplications: slices.Clone(l.archivedApplications),
		}
		read.sourceCompared = maps.Clone(l.sourceCompared)
		if l.menuSession != nil {
			read.menuSession = proto.Clone(l.menuSession).(*contracts.MitigationSession)
		}
	})
	request.isolatedRead = true
	if prepareErr != nil {
		return read, ToolResponse{Command: request.Command, Error: prepareErr.Error(), Summary: prepareErr.Error()}, false
	}
	return read, read.Handle(ctx, request), true
}

// publishRead merges what a read learned into the loop and records the call
// once. The caller holds operationMu for reading.
func (l *ResponderLoop) publishRead(ctx context.Context, request ToolRequest, read *ResponderLoop, response ToolResponse, prepared bool) ToolResponse {
	l.locked(func() {
		if prepared {
			l.Request.Findings = read.Request.Findings
			l.Request.DriftEvents = read.Request.DriftEvents
		}
		if prepared && (request.Command == "status" || request.Command == "diagnose" && request.ProgramID == "") {
			l.findings = read.findings
			l.drift = read.drift
		}
		l.runs = append(l.runs, read.runs...)
		if read.sourceCompared != nil {
			if l.sourceCompared == nil {
				l.sourceCompared = map[string]bool{}
			}
			maps.Copy(l.sourceCompared, read.sourceCompared)
		}
		if read.menu != nil {
			l.menu = read.menu
			l.menuSession = read.menuSession
			l.menuEntries.advertise(read.menuEntries.entries)
		}
		if request.Command == "detect" && request.Name == "" && request.Finding == "" && len(request.DetectorIDs) == 0 && response.Error == "" {
			appendNote(&response, l.detectNote(response.Findings))
			appendNote(&response, l.Investigations.DetectLine())
		}
		if request.Command == "detect" && prepared && response.Error == "" && showsNewFindings(request, response.Text) {
			live := l.liveRequest()
			for _, key := range newKeys(newSinceHandoff(response.Findings, l.handoffKeys, alertKeys(&live))) {
				if l.newShown == nil {
					l.newShown = map[string]bool{}
				}
				l.newShown[key] = true
			}
		}
		if request.Command == "detect" {
			l.appendReportNotes(&response)
		}
		l.stampProvenance(ctx, request, &response)
		raw, _ := json.Marshal(request)
		l.calls = append(l.calls, ToolCall{Command: request.Command, At: l.clock().UTC(), RequestJSON: string(raw), ResponseJSON: string(recordedToolResponseJSON(response, nil)), Error: response.Error, Summary: response.Summary})
		if err := l.persistToolState(ctx); err != nil {
			response.Error = err.Error()
			response.Summary = response.Error
		}
	})
	return response
}
