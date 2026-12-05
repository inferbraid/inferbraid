package discovery

import (
	"encoding/json"
	"strconv"
)

func refreshRegistrationKey(reg RefreshRegistration) string {
	key, _ := json.Marshal([4]string{reg.ReleaseGroup, reg.InstanceID, reg.SessionGeneration, reg.RefreshID})
	return string(key)
}

func observationClaimKey(generation uint64, claimID string) string {
	return strconv.FormatUint(generation, 10) + ":" + claimID
}

// expireObservations requeues live attempts from expired claims and discards
// stale results. Old records without registration timestamps are never used
// to grant freshness after upgrade.
func (a *Authority) expireObservations(state *partitionState) {
	now := a.now()
	for id, refresh := range state.Refreshes {
		if refresh == nil || !now.Before(refresh.RegisteredAt.Add(a.options.RefreshTTL)) {
			delete(state.Refreshes, id)
		}
	}
	pending := state.Pending[:0]
	for _, id := range state.Pending {
		if refresh := state.Refreshes[id]; refresh != nil && refresh.Status == refreshPending {
			pending = append(pending, id)
		}
	}
	state.Pending = pending
	for id, record := range state.Rounds {
		if record == nil {
			delete(state.Rounds, id)
			continue
		}
		if !record.Invalidated && record.Acknowledged == nil {
			expired := !now.Before(record.Round.ClaimedAt.Add(a.options.ClaimTTL))
			for _, registration := range record.Round.Refreshes {
				refresh := state.Refreshes[refreshRegistrationKey(registration)]
				if refresh == nil || refresh.Status != refreshClaimed || refresh.RoundID != id {
					expired = true
				}
			}
			if expired {
				record.Invalidated = true
				for _, registration := range record.Round.Refreshes {
					key := refreshRegistrationKey(registration)
					if refresh := state.Refreshes[key]; refresh != nil &&
						refresh.Status == refreshClaimed && refresh.RoundID == id {
						refresh.Status, refresh.RoundID = refreshPending, ""
						state.Pending = append(state.Pending, key)
					}
				}
			}
		}
		if !now.Before(record.Round.ClaimedAt.Add(a.options.RefreshTTL)) {
			delete(state.Rounds, id)
		}
	}
	for claim, id := range state.Claims {
		if state.Rounds[id] == nil {
			delete(state.Claims, claim)
		}
	}
}
