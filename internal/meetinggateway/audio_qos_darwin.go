// SPDX-License-Identifier: Apache-2.0
//go:build darwin && cgo

package meetinggateway

/*
#include <pthread.h>
#include <pthread/qos.h>
static int voice_qos(void) {
	return pthread_set_qos_class_self_np(QOS_CLASS_USER_INITIATED, 0);
}
*/
import "C"

func bindAudioThread() bool { return C.voice_qos() == 0 }
