package testutil

// MessageFaults describes deterministic local transport faults. Map keys and
// Order entries refer to indexes in the original message slice.
type MessageFaults struct {
	// Order controls delivery order. Empty means original order.
	Order []int
	// Drop omits selected messages.
	Drop map[int]bool
	// HalfWrite limits selected messages to the specified byte count.
	HalfWrite map[int]int
	// DisconnectAfter stops after this many deliveries. Zero means no limit.
	DisconnectAfter int
}

// ScriptMessages applies message loss, reorder, half-write, and disconnect
// behavior without touching a real network.
func ScriptMessages(messages [][]byte, faults MessageFaults) [][]byte {
	order := faults.Order
	if len(order) == 0 {
		order = make([]int, len(messages))
		for i := range messages {
			order[i] = i
		}
	}
	deliveries := make([][]byte, 0, len(order))
	for _, index := range order {
		if index < 0 || index >= len(messages) || faults.Drop[index] {
			continue
		}
		message := messages[index]
		if limit, ok := faults.HalfWrite[index]; ok {
			if limit < 0 {
				limit = 0
			}
			if limit < len(message) {
				message = message[:limit]
			}
		}
		deliveries = append(deliveries, append([]byte(nil), message...))
		if faults.DisconnectAfter > 0 && len(deliveries) >= faults.DisconnectAfter {
			break
		}
	}
	return deliveries
}
