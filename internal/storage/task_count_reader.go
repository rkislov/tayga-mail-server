package storage

import "context"

// TaskCountReader retains mail-flag reconciliation and task visibility rules
// while avoiding full task payloads for a folder's TotalCount.
type TaskCountReader interface {
	CountTasks(context.Context, string) (int, error)
}
