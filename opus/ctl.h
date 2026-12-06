#ifndef WAVOIP_OPUS_CTL_H
#define WAVOIP_OPUS_CTL_H

#include <opus.h>

int wavoip_opus_encoder_set(OpusEncoder *st, int request, opus_int32 value);
int wavoip_opus_encoder_get(OpusEncoder *st, int request, opus_int32 *value);

#endif
