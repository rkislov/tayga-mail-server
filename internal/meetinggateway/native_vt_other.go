// SPDX-License-Identifier: Apache-2.0
//go:build !darwin || !cgo

package meetinggateway

import (
	"context"
	"errors"

	"github.com/pion/rtp"
)

const nativeVTAvailable = false

func (v *videoEncoder) nativeVideo(context.Context, accessUnit, func(*rtp.Packet) error) error {
	return errors.New("native VideoToolbox requires macOS and cgo")
}
