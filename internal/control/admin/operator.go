package admin

import adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"

// OperatorTokenGrant is limited to mirroring native CRDs, publishing releases,
// reading their status, and maintaining discovery state.
func OperatorTokenGrant() TokenGrant {
	return TokenGrant{
		Subject:        "operator",
		AllowCRDSource: true,
		Permissions: map[string]bool{
			adminv1.PermissionEntryWrite:       true,
			adminv1.PermissionEntryRead:        true,
			adminv1.PermissionEntryDelete:      true,
			adminv1.PermissionRouteWrite:       true,
			adminv1.PermissionRouteRead:        true,
			adminv1.PermissionRouteDelete:      true,
			adminv1.PermissionPoolWrite:        true,
			adminv1.PermissionPoolRead:         true,
			adminv1.PermissionPoolDelete:       true,
			adminv1.PermissionPluginWrite:      true,
			adminv1.PermissionPluginRead:       true,
			adminv1.PermissionPluginDelete:     true,
			adminv1.PermissionCredentialWrite:  true,
			adminv1.PermissionCredentialRead:   true,
			adminv1.PermissionCredentialDelete: true,
			adminv1.PermissionReleaseCreate:    true,
			adminv1.PermissionReleaseRead:      true,
			adminv1.PermissionStatusRead:       true,
			adminv1.PermissionDiscoveryRead:    true,
			adminv1.PermissionDiscoveryWrite:   true,
			adminv1.PermissionObservationClaim: true,
		},
	}
}
