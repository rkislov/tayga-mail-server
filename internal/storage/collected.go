package storage

import "errors"

var ErrCollectedDuplicate = errors.New("source message already collected")

var ErrCollectionLeaseExpired = errors.New("collection lease expired or does not own the destination mailbox")
