package pipeline

import (
	"context"
	"encoding/json"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// TraceEvent is one redacted diagnostic step for Explain/Shadow.
type TraceEvent struct {
	Stage   string `json:"stage"`
	MountID string `json:"mountId,omitempty"`
	Status  string `json:"status"`
	Detail  any    `json:"detail,omitempty"`
}

// ExplainResult is a side-effect-free simulation against an applied plan.
type ExplainResult struct {
	Revision    string
	Mode        plugin.CallMode
	Selected    map[string]string
	Trace       []TraceEvent
	SideEffects []string // always empty; retained for audit clarity
}

// Explain simulates L1/L2 against the applied plan without dialing, charging
// quota, taking leases, or writing business state. Side-effect stages are
// marked unsupported rather than executed.
func (r *Runner) Explain(ctx context.Context, in DecisionRequest) (ExplainResult, error) {
	mode := in.Mode
	if mode == "" || mode == plugin.CallModeLive {
		mode = plugin.CallModeExplain
	}
	in.Mode = mode
	result := ExplainResult{
		Revision:    in.Plan.Revision,
		Mode:        mode,
		SideEffects: []string{},
		Selected:    map[string]string{},
	}

	candidates := eligiblePools(in, nil)
	if len(candidates) == 0 {
		result.Trace = append(result.Trace, TraceEvent{
			Stage: plugin.StageSelect, Status: "no_eligible_target",
		})
		return result, nil
	}

	for _, stage := range matchingStagesInNamespace(in.Plan.Stages, in.Route.RouteNamespace(), in.Entry.EntryID, in.Route.RouteKey, plugin.StageRequestAdmit) {
		result.Trace = append(result.Trace, TraceEvent{
			Stage: plugin.StageRequestAdmit, MountID: stage.MountID,
			Status: "unsupported",
			Detail: map[string]string{"reason": "side_effect_stage_skipped"},
		})
	}

	poolCandidates := make([]plugin.Candidate, 0, len(candidates))
	for _, pool := range candidates {
		poolCandidates = append(poolCandidates, plugin.Candidate{
			ID: pool.ID, Generation: pool.UID, Attrs: pool.Capabilities,
		})
	}

	poolCandidates, events, l1Blocked, err := r.explainL1(ctx, in, poolCandidates)
	result.Trace = append(result.Trace, events...)
	if err != nil {
		result.Trace = append(result.Trace, TraceEvent{
			Stage: "l1", Status: "error", Detail: map[string]string{"class": "plugin_failure"},
		})
		return result, nil
	}
	if l1Blocked {
		result.Selected = map[string]string{}
		result.Trace = append(result.Trace, TraceEvent{
			Stage: "explain", Status: "partial",
			Detail: map[string]string{"reason": "required_external_stage_unsupported"},
		})
		return result, nil
	}
	if len(poolCandidates) == 0 {
		result.Trace = append(result.Trace, TraceEvent{Stage: plugin.StageSelect, Status: "no_eligible_target"})
		return result, nil
	}

	selectedPoolID := poolCandidates[0].ID
	result.Selected["poolId"] = selectedPoolID
	pool, ok := poolByResource(candidates, in.Route.RouteNamespace(), selectedPoolID)
	if !ok {
		result.Trace = append(result.Trace, TraceEvent{
			Stage: plugin.StageSelect, Status: "illegal_candidate",
			Detail: map[string]string{"candidateId": selectedPoolID},
		})
		return result, nil
	}

	for _, stage := range matchingStagesInNamespace(in.Plan.Stages, in.Route.RouteNamespace(), in.Entry.EntryID, in.Route.RouteKey, plugin.StageAdmit) {
		result.Trace = append(result.Trace, TraceEvent{
			Stage: plugin.StageAdmit, MountID: stage.MountID,
			Status: "unsupported",
			Detail: map[string]string{"reason": "side_effect_stage_skipped"},
		})
	}
	for _, stage := range matchingStagesInNamespace(in.Plan.Stages, in.Route.RouteNamespace(), in.Entry.EntryID, in.Route.RouteKey, plugin.StageFailover) {
		result.Trace = append(result.Trace, TraceEvent{
			Stage: plugin.StageFailover, MountID: stage.MountID,
			Status: "unsupported",
			Detail: map[string]string{"reason": "attempt_failover_not_simulated"},
		})
	}

	endpoints, err := r.poolEndpoints(in.Plan.ReleaseGroup, pool)
	if err != nil {
		result.Trace = append(result.Trace, TraceEvent{
			Stage: plugin.StagePick, Status: "unavailable",
			Detail: map[string]string{"reason": RoutingFailureReason(err)},
		})
		return result, nil
	}
	if len(endpoints) == 0 {
		result.Trace = append(result.Trace, TraceEvent{Stage: plugin.StagePick, Status: "no_eligible_target"})
		return result, nil
	}
	if pool.Kind == "external" {
		result.Selected["endpointId"] = endpoints[0].ID
		result.Selected["endpointGeneration"] = endpoints[0].Generation
		result.Trace = append(result.Trace, TraceEvent{
			Stage: plugin.StagePick, Status: "skipped_l2",
			Detail: map[string]string{"reason": "external_pool_skips_l2", "endpointId": endpoints[0].ID},
		})
		return result, nil
	}

	endpointCandidates := endpointPluginCandidates(endpoints)
	endpointCandidates, l2Events, l2Blocked, err := r.explainL2(ctx, in, pool.ID, endpointCandidates)
	result.Trace = append(result.Trace, l2Events...)
	if err != nil {
		result.Selected = map[string]string{}
		result.Trace = append(result.Trace, TraceEvent{
			Stage: "l2", Status: "error", Detail: map[string]string{"class": "plugin_failure"},
		})
		return result, nil
	}
	if l2Blocked {
		result.Selected = map[string]string{}
		result.Trace = append(result.Trace, TraceEvent{
			Stage: "explain", Status: "partial",
			Detail: map[string]string{"reason": "required_external_stage_unsupported"},
		})
		return result, nil
	}
	if len(endpointCandidates) == 0 {
		result.Trace = append(result.Trace, TraceEvent{Stage: plugin.StagePick, Status: "no_eligible_target"})
		return result, nil
	}
	selected := endpointCandidates[0]
	result.Selected["endpointId"] = selected.ID
	result.Selected["endpointGeneration"] = selected.Generation

	for _, stage := range matchingPoolStagesInNamespace(in.Plan.Stages, in.Route.RouteNamespace(), pool.ID, plugin.StagePostSchedule) {
		result.Trace = append(result.Trace, TraceEvent{
			Stage: plugin.StagePostSchedule, MountID: stage.MountID,
			Status: "unsupported",
			Detail: map[string]string{"reason": "side_effect_stage_skipped"},
		})
	}
	result.Trace = append(result.Trace, TraceEvent{
		Stage:  "execute",
		Status: "skipped",
		Detail: map[string]string{"reason": "diagnostics_never_dial"},
	})
	return result, nil
}

func (r *Runner) explainL1(
	ctx context.Context,
	in DecisionRequest,
	poolCandidates []plugin.Candidate,
) ([]plugin.Candidate, []TraceEvent, bool, error) {
	var events []TraceEvent
	blocked := false
	for _, stage := range matchingStagesInNamespace(in.Plan.Stages, in.Route.RouteNamespace(), in.Entry.EntryID, in.Route.RouteKey, plugin.StageMatch) {
		if !builtinStage(stage) {
			events = append(events, TraceEvent{
				Stage: plugin.StageMatch, MountID: stage.MountID, Status: "unsupported",
				Detail: map[string]string{"reason": "external_stage_not_simulated"},
			})
			blocked = true
			continue
		}
		matcher := r.L1Matchers[stage.MountID]
		if matcher == nil {
			events = append(events, TraceEvent{
				Stage: plugin.StageMatch, MountID: stage.MountID, Status: "unavailable",
			})
			return nil, events, blocked, unavailable("l1_unavailable", stage.MountID)
		}
		result, err := matcher.Match(stageContext(ctx, in, stage), plugin.L1DecisionInput{
			Meta: in.Meta, Subject: in.Subject, Attrs: in.Attrs, Candidates: poolCandidates,
		})
		if err != nil {
			return nil, events, blocked, err
		}
		before := candidateIDs(poolCandidates)
		poolCandidates, err = applyPreferences(poolCandidates, result.PreferredIDs)
		if err != nil {
			return nil, events, blocked, err
		}
		events = append(events, TraceEvent{
			Stage: plugin.StageMatch, MountID: stage.MountID, Status: "evaluated",
			Detail: map[string]any{
				"before": before, "preferredIds": append([]string(nil), result.PreferredIDs...),
				"after": candidateIDs(poolCandidates),
			},
		})
	}
	for _, stage := range matchingStagesInNamespace(in.Plan.Stages, in.Route.RouteNamespace(), in.Entry.EntryID, in.Route.RouteKey, plugin.StageFilter) {
		if !builtinStage(stage) {
			events = append(events, TraceEvent{
				Stage: plugin.StageFilter, MountID: stage.MountID, Status: "unsupported",
				Detail: map[string]string{"reason": "external_stage_not_simulated"},
			})
			blocked = true
			continue
		}
		filterer := r.L1Filterers[stage.MountID]
		if filterer == nil {
			events = append(events, TraceEvent{
				Stage: plugin.StageFilter, MountID: stage.MountID, Status: "unavailable",
			})
			return nil, events, blocked, unavailable("l1_unavailable", stage.MountID)
		}
		result, err := filterer.Filter(stageContext(ctx, in, stage), plugin.L1DecisionInput{
			Meta: in.Meta, Subject: in.Subject, Attrs: in.Attrs, Candidates: poolCandidates,
		})
		if err != nil {
			return nil, events, blocked, err
		}
		before := candidateIDs(poolCandidates)
		poolCandidates, err = applyFilter(poolCandidates, result.CandidateIDs)
		if err != nil {
			return nil, events, blocked, err
		}
		events = append(events, TraceEvent{
			Stage: plugin.StageFilter, MountID: stage.MountID, Status: "evaluated",
			Detail: map[string]any{
				"before": before, "keptIds": append([]string(nil), result.CandidateIDs...),
				"after": candidateIDs(poolCandidates),
			},
		})
	}
	if len(poolCandidates) == 0 {
		return poolCandidates, events, blocked, nil
	}
	for _, stage := range matchingStagesInNamespace(in.Plan.Stages, in.Route.RouteNamespace(), in.Entry.EntryID, in.Route.RouteKey, plugin.StageSelect) {
		if !builtinStage(stage) {
			events = append(events, TraceEvent{
				Stage: plugin.StageSelect, MountID: stage.MountID, Status: "unsupported",
				Detail: map[string]string{"reason": "external_stage_not_simulated"},
			})
			blocked = true
			continue
		}
		selector := r.L1Selectors[stage.MountID]
		if selector == nil {
			events = append(events, TraceEvent{
				Stage: plugin.StageSelect, MountID: stage.MountID, Status: "unavailable",
			})
			return nil, events, blocked, unavailable("l1_unavailable", stage.MountID)
		}
		result, err := selector.Select(stageContext(ctx, in, stage), plugin.L1DecisionInput{
			Meta: in.Meta, Subject: in.Subject, Attrs: in.Attrs, Candidates: poolCandidates,
		})
		if err != nil {
			return nil, events, blocked, err
		}
		if err := validatePoolSelection(poolCandidates, result.CandidateID, stage, in.Route.RouteNamespace()); err != nil {
			return nil, events, blocked, err
		}
		events = append(events, TraceEvent{
			Stage: plugin.StageSelect, MountID: stage.MountID, Status: "evaluated",
			Detail: map[string]any{"selectedId": result.CandidateID},
		})
		selected, _ := pluginCandidateByID(poolCandidates, result.CandidateID)
		poolCandidates = []plugin.Candidate{selected}
	}
	return poolCandidates, events, blocked, nil
}

func (r *Runner) explainL2(
	ctx context.Context,
	in DecisionRequest,
	poolID string,
	endpointCandidates []plugin.Candidate,
) ([]plugin.Candidate, []TraceEvent, bool, error) {
	var events []TraceEvent
	blocked := false
	for _, stage := range matchingPoolStagesInNamespace(in.Plan.Stages, in.Route.RouteNamespace(), poolID, plugin.StageFilter) {
		if !builtinStage(stage) {
			events = append(events, TraceEvent{
				Stage: plugin.StageFilter, MountID: stage.MountID, Status: "unsupported",
				Detail: map[string]string{"reason": "external_stage_not_simulated"},
			})
			blocked = true
			continue
		}
		filterer := r.L2Filterers[stage.MountID]
		if filterer == nil {
			events = append(events, TraceEvent{
				Stage: plugin.StageFilter, MountID: stage.MountID, Status: "unavailable",
			})
			return nil, events, blocked, unavailable("l2_unavailable", stage.MountID)
		}
		result, err := filterer.Filter(stageContext(ctx, in, stage), plugin.L2DecisionInput{
			PoolID: poolID, Meta: in.Meta, Candidates: endpointCandidates,
		})
		if err != nil {
			return nil, events, blocked, err
		}
		before := candidateIDs(endpointCandidates)
		endpointCandidates, err = applyFilter(endpointCandidates, result.CandidateIDs)
		if err != nil {
			return nil, events, blocked, err
		}
		events = append(events, TraceEvent{
			Stage: plugin.StageFilter, MountID: stage.MountID, Status: "evaluated",
			Detail: map[string]any{
				"before": before, "keptIds": append([]string(nil), result.CandidateIDs...),
				"after": candidateIDs(endpointCandidates),
			},
		})
	}
	if len(endpointCandidates) == 0 {
		return endpointCandidates, events, blocked, nil
	}
	aggregator := newScoreAggregator()
	for _, stage := range matchingPoolStagesInNamespace(in.Plan.Stages, in.Route.RouteNamespace(), poolID, plugin.StageScore) {
		if !builtinStage(stage) {
			events = append(events, TraceEvent{
				Stage: plugin.StageScore, MountID: stage.MountID, Status: "unsupported",
				Detail: map[string]string{"reason": "external_stage_not_simulated"},
			})
			if !stage.Optional {
				blocked = true
			}
			continue
		}
		scorer := r.L2Scorers[stage.MountID]
		if scorer == nil {
			events = append(events, TraceEvent{
				Stage: plugin.StageScore, MountID: stage.MountID, Status: "unavailable",
			})
			return nil, events, blocked, unavailable("l2_unavailable", stage.MountID)
		}
		result, err := scorer.Score(stageContext(ctx, in, stage), plugin.L2DecisionInput{
			PoolID: poolID, Meta: scoreMetadata(in, stage), Candidates: endpointCandidates,
			AggregatedScores: aggregator.result(endpointCandidates),
		})
		if err != nil {
			return nil, events, blocked, err
		}
		apply, err := scoreResultUsage(stage, result, false)
		if err != nil {
			return nil, events, blocked, err
		}
		if apply {
			if err := aggregator.merge(endpointCandidates, result.Scores, stage.ScoreWeight); err != nil {
				return nil, events, blocked, err
			}
		}
		redacted := make([]map[string]any, 0, len(result.Scores))
		for _, score := range result.Scores {
			redacted = append(redacted, map[string]any{
				"candidateId": score.CandidateID, "score": score.Score,
			})
		}
		detail := map[string]any{"scores": redacted}
		if builtinStage(stage) && stage.PluginName == "session-sticky" && in.Affinity == "" {
			detail["reason"] = "affinity_hint_absent"
		}
		events = append(events, TraceEvent{
			Stage: plugin.StageScore, MountID: stage.MountID, Status: "evaluated",
			Detail: detail,
		})
	}
	aggregated := aggregator.result(endpointCandidates)
	if len(aggregated) > 0 {
		var err error
		endpointCandidates, err = applyScores(endpointCandidates, aggregated)
		if err != nil {
			return nil, events, blocked, err
		}
	}
	selected := endpointCandidates[0]
	for _, stage := range matchingPoolStagesInNamespace(in.Plan.Stages, in.Route.RouteNamespace(), poolID, plugin.StagePick) {
		if !builtinStage(stage) {
			events = append(events, TraceEvent{
				Stage: plugin.StagePick, MountID: stage.MountID, Status: "unsupported",
				Detail: map[string]string{"reason": "external_stage_not_simulated"},
			})
			blocked = true
			continue
		}
		picker := r.L2Pickers[stage.MountID]
		if picker == nil {
			events = append(events, TraceEvent{
				Stage: plugin.StagePick, MountID: stage.MountID, Status: "unavailable",
			})
			return nil, events, blocked, unavailable("l2_unavailable", stage.MountID)
		}
		result, err := picker.Pick(stageContext(ctx, in, stage), plugin.L2DecisionInput{
			PoolID: poolID, Meta: in.Meta, Candidates: endpointCandidates,
			AggregatedScores: aggregated,
		})
		if err != nil {
			return nil, events, blocked, err
		}
		candidate, err := validateEndpointSelection(endpointCandidates, result.CandidateID)
		if err != nil {
			return nil, events, blocked, err
		}
		selected = candidate
		detail := map[string]any{"selectedId": result.CandidateID}
		if result.PlanType != "" {
			detail["planType"] = result.PlanType
		}
		if result.PlanVersion != "" {
			detail["planVersion"] = result.PlanVersion
		}
		events = append(events, TraceEvent{
			Stage: plugin.StagePick, MountID: stage.MountID, Status: "evaluated", Detail: detail,
		})
	}
	return []plugin.Candidate{selected}, events, blocked, nil
}

func candidateIDs(candidates []plugin.Candidate) []string {
	ids := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		ids = append(ids, candidate.ID)
	}
	return ids
}

// MarshalTrace encodes an ExplainResult for Admin ExplainResponse.Trace.
func MarshalTrace(result ExplainResult) (json.RawMessage, error) {
	payload := map[string]any{
		"mode":        result.Mode,
		"selected":    result.Selected,
		"sideEffects": result.SideEffects,
		"events":      result.Trace,
		"redacted":    true,
	}
	return json.Marshal(payload)
}

// IsReadOnlyMode reports whether the call must avoid leases, dials, and writes.
func IsReadOnlyMode(mode plugin.CallMode) bool {
	return mode == plugin.CallModeShadow || mode == plugin.CallModeExplain
}
