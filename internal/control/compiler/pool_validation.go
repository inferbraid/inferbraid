package compiler

import (
	"fmt"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/backendpool"
)

// ValidateExternalPoolSpec checks the constraints that must hold both for new
// declarations and for previously stored revisions selected at publish time.
func ValidateExternalPoolSpec(namespace, name string, spec adminv1.BackendPoolSpec) []adminv1.Issue {
	if spec.Kind != backendpool.External {
		return nil
	}
	resource := resourceName("BackendPool", namespace, name)
	var issues []adminv1.Issue
	pipeline := spec.L2Pipeline
	if len(pipeline.Match)+len(pipeline.Filter)+len(pipeline.Select)+len(pipeline.Admit)+
		len(pipeline.Failover)+len(pipeline.Score)+len(pipeline.Pick)+len(pipeline.PostSchedule) != 0 {
		issues = append(issues, issue(IssueStageConflict, resource, "spec.l2Pipeline", "external pools cannot configure L2 stages"))
	}
	if spec.Discovery != nil {
		issues = append(issues, issue(IssueInvalidDeclaration, resource, "spec.discovery", "external pools cannot configure dynamic discovery"))
	}
	if err := backendpool.ValidateExternalEndpointCount(len(spec.StaticEndpoints)); err != nil {
		issues = append(issues, issue(IssueInvalidEndpoint, resource, "spec.staticEndpoints", err.Error()))
	}
	for i, endpoint := range spec.StaticEndpoints {
		if endpoint.ID == "" {
			issues = append(issues, issue(IssueInvalidEndpoint, resource, fmt.Sprintf("spec.staticEndpoints[%d].id", i), "endpoint ID is required"))
		}
		if err := backendpool.ValidateExternalAddress(endpoint.Address); err != nil {
			issues = append(issues, issue(IssueInvalidEndpoint, resource, fmt.Sprintf("spec.staticEndpoints[%d].address", i), err.Error()))
		}
	}
	return issues
}
