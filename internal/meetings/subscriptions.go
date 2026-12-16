// SPDX-License-Identifier: Apache-2.0
package meetings

import (
	"encoding/json"

	"github.com/tayga/tms/internal/meetingmedia"
)

// Omission preserves a subscription. An empty array explicitly unsubscribes.
// Decode elements as pointers so a null can never turn into the host slot.
type SubscriptionSlots []int

func (slots *SubscriptionSlots) UnmarshalJSON(wire []byte) error {
	var values []*int
	if err := json.Unmarshal(wire, &values); err != nil || values == nil || len(values) > meetingmedia.MaxVideoWindows {
		return ErrInvalid
	}
	next := make(SubscriptionSlots, len(values))
	for i, value := range values {
		if value == nil {
			return ErrInvalid
		}
		next[i] = *value
	}
	*slots = next
	return nil
}
