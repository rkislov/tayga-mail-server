// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"encoding/binary"
	"encoding/json"
	"math"
	"time"

	"github.com/tayga/tms/internal/storage"
)

var mapiTaskPropertyTags = [...]uint32{
	0x81010003, // PidLidTaskStatus
	0x81020005, // PidLidPercentComplete
	0x81040040, // PidLidTaskStartDate
	0x81050040, // PidLidTaskDueDate
	0x810f0040, // PidLidTaskDateCompleted
	0x811c000b, // PidLidTaskComplete
}

func mapiTaskProperty(task *storage.Task, tag uint32) []byte {
	switch tag {
	case 0x81010003:
		if task.Completed {
			return mapiWords(2)
		}
		switch task.Status {
		case storage.TaskInProgress:
			return mapiWords(1)
		case storage.TaskWaitingOnOthers:
			return mapiWords(3)
		case storage.TaskDeferred:
			return mapiWords(4)
		default:
			return mapiWords(0)
		}
	case 0x81020005:
		return binary.LittleEndian.AppendUint64(nil, math.Float64bits(task.PercentComplete/100))
	case 0x811c000b:
		return []byte{byte(bool01(task.Completed))}
	case 0x81040040:
		var metadata map[string]string
		if json.Unmarshal([]byte(task.EWSProperties), &metadata) == nil {
			return mapiTaskDate(taskMetadataText(metadata, "task:StartDate"))
		}
	case 0x81050040:
		return mapiTaskDate(task.Due)
	case 0x810f0040:
		if task.Completed {
			return mapiTaskDate(task.CompletedAt)
		}
	}
	return nil
}

func mapiTaskDate(raw string) []byte {
	value, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return nil
	}
	return mapiFileTime(value)
}
