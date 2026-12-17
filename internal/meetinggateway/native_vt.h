// SPDX-License-Identifier: Apache-2.0
#pragma once
#include <stdint.h>
typedef struct tg_vt tg_vt;
tg_vt *tg_vt_new(int hevc);
void tg_vt_free(tg_vt *);
int tg_vt_format(tg_vt *, const uint8_t *, int, const uint8_t *, int, const uint8_t *, int);
int tg_vt_picture(tg_vt *, const uint8_t *, int, int, int, int, int);
int tg_vt_output(tg_vt *, uint8_t *, int);
