// SPDX-License-Identifier: Apache-2.0
//go:build !linux && (!darwin || !cgo)

package meetinggateway

func bindAudioThread() bool { return false }
