// SPDX-License-Identifier: Apache-2.0
package meetingmedia

type RecordingCommand struct {
	Scope     string `json:"scope,omitempty"`
	GroupID   string `json:"group_id,omitempty"`
	Part      int    `json:"part,omitempty"`
	StartedMS int64  `json:"started_ms,omitempty"`
	Automatic bool   `json:"automatic,omitempty"`
	Owner     string `json:"owner"`
	Action    string `json:"action"`
	Layout    string `json:"layout"`
	Screen    string `json:"screen"`
}

type RecordingStatus struct {
	Speech bool   `json:"speech,omitempty"`
	Status string `json:"status"`
}

func (c RecordingCommand) Valid() bool {
	legacy := c.Scope == "" && c.GroupID == "" && c.Part == 0 && c.StartedMS == 0 && !c.Automatic
	if !legacy && (!ValidArchiveScope(c.Scope) || !ArchiveID(c.GroupID) || c.Part < 1 || c.Part > MaxArchiveParts || c.StartedMS <= 0) {
		return false
	}
	return (c.Action == "start" || c.Action == "stop" || c.Action == "status") &&
		(c.Layout == "grid" || c.Layout == "speaker") && (c.Screen == "combined" || c.Screen == "separate")
}
