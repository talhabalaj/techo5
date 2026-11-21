// techo5-pryon: Amazon's own "Alexa" wake word engine (libpryon.so, from the Echo Dot 2nd gen's Fire OS) as a
// small helper the daemon talks to over pipes.
//
// The Dot keeps its Fire OS system partitions untouched (mmcblk0p13, p14). libpryon and the stock ALEXA model are
// there, and they are bionic ARM code, so this helper is built against them with the NDK and runs chrooted into a
// read-only mount of that partition (echod/internal/lib/pryon sets it up). The API is a process-wide singleton;
// its call sequence, result layout and client properties are from echo-dot-assist's reverse engineering
// (github.com/Gamer92000/echo-dot-assist, MIT: docs/re-pryon.md, src/include/pryon_api.h, src/hassmic/wake_pryon.c).
//
// stdin: messages of one type byte, a little-endian u16 payload length in bytes, then the payload:
//   'a'  audio: int16 little-endian samples, 16 kHz mono (the wake word's frames)
//   'p'  a client property, "name=value" (AudioPlayerState=1 while music plays lowers the threshold, as on stock)
//   'r'  a gap in the audio: the session ends and the properties are pushed again
// stdout: one line per event, flushed:
//   ready
//   accept <keyword> <classifier score> <begin sample> <end sample>
//   nearmiss <keyword> <classifier score>
// stderr: the library's warnings and errors. EOF on stdin ends it.
//
//   techo5-pryon [manifest]
//
// Build: tools/pryon/build.sh (the NDK, linked against the Dot's own libpryon.so and libz.so).

#include <pthread.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

#include "pryon_api.h"

#define DEFAULT_MANIFEST "/system/local/models/keyword/en-US/ALEXA/pryon.manifest"
#define MODEL_SET "techo5-ms"
#define DECODER "techo5-dec"
#define MAX_PROPS 8

static pthread_mutex_t out_lock = PTHREAD_MUTEX_INITIALIZER;

// The classifier's score is not in the result struct; the library logs it on the decoder thread just before the
// result callback, so the last one logged belongs to the result that follows.
static volatile double last_score;

static PryonClientProperty props[MAX_PROPS];
static unsigned nprops;

static void on_log(int level, const char *tag, const char *msg)
{
    const char *s;
    (void)tag;
    if (msg && (s = strstr(msg, "classifier_score=")) != NULL) last_score = atof(s + 17);
    // 4 is INFO, 5 DEBUG: several lines a detection. Below that is worth seeing. Two warnings come with most
    // accepted words and mean nothing here (wake_pryon.c): the fingerprint's frame indices, and window averages
    // asked for before the model was loaded.
    if (level > 3 || !msg || strstr(msg, "itmask frame indices")
        || strstr(msg, "WindowAverageTracker request for average is before existing history"))
        return;
    fprintf(stderr, "pryon: %s\n", msg);
}

static void emit(const char *line)
{
    pthread_mutex_lock(&out_lock);
    fputs(line, stdout);
    fflush(stdout);
    pthread_mutex_unlock(&out_lock);
}

static void on_result(const char *decoderId, PryonEnumeratedResult *r)
{
    char line[160];
    const char *kw = r->keyword ? r->keyword : "?";
    (void)decoderId;
    if (r->detectionType == PRYON_DETECTION_TYPE_ACCEPT)
        snprintf(line, sizeof line, "accept %s %.4f %llu %llu\n", kw, last_score,
                 (unsigned long long)r->beginSampleIndex, (unsigned long long)r->endSampleIndex);
    else if (r->detectionType == PRYON_DETECTION_TYPE_NEAR_MISS)
        snprintf(line, sizeof line, "nearmiss %s %.4f\n", kw, last_score);
    else
        return;
    emit(line);
}

static void push_props(void)
{
    PryonClientEvent ev[MAX_PROPS];
    for (unsigned i = 0; i < nprops; i++) { ev[i].one = 1; ev[i].property = &props[i]; }
    if (nprops && PryonDecoder_PushClientEvents(DECODER, ev, nprops))
        fprintf(stderr, "pryon: client properties refused\n");
}

static void set_prop(char *nv)
{
    char *eq = strchr(nv, '=');
    unsigned i;
    if (!eq || eq == nv) return;
    *eq = 0;
    for (i = 0; i < nprops && strcmp(props[i].name, nv); i++) ;
    if (i == nprops) {
        if (nprops == MAX_PROPS) return;
        props[nprops++].name = strdup(nv);
    }
    props[i].value = atoll(eq + 1);
    push_props();
}

static int read_full(void *buf, size_t n)
{
    unsigned char *p = buf;
    while (n) {
        ssize_t got = read(0, p, n);
        if (got <= 0) return -1;
        p += got; n -= (size_t)got;
    }
    return 0;
}

int main(int argc, char **argv)
{
    const char *manifest = argc > 1 ? argv[1] : DEFAULT_MANIFEST;
    PryonMultichannelAudioFormat fmt;
    static unsigned char payload[65536];
    uint64_t index = 0;

    PryonApi_SetLoggingCallback(on_log);
    PryonApi_SetEnumeratedResultCallback(on_result);
    if (PryonModelSet_New(MODEL_SET, manifest, "")) {
        fprintf(stderr, "pryon: the model set at %s would not load\n", manifest);
        return 1;
    }
    PryonDecoder_NewPryonMultichannelAudioFormat_Default(&fmt);
    if (PryonDecoder_NewSpotterAudioDecoder(DECODER, MODEL_SET, "pryon", fmt, "{}")) {
        fprintf(stderr, "pryon: the decoder would not start\n");
        return 1;
    }
    emit("ready\n");

    for (;;) {
        unsigned char head[3];
        unsigned len;
        if (read_full(head, 3)) break;
        len = head[1] | (unsigned)head[2] << 8;
        if (len && read_full(payload, len)) break;
        switch (head[0]) {
        case 'a':
            PryonDecoder_PushAudioEventSamples(DECODER, index, (const int16_t *)payload, len / 2);
            index += len / 2;
            break;
        case 'p':
            payload[len < sizeof payload ? len : sizeof payload - 1] = 0;
            set_prop((char *)payload);
            break;
        case 'r':
            PryonDecoder_SessionEnd(DECODER);
            push_props();
            break;
        }
    }

    PryonDecoder_Delete(DECODER);
    PryonModelSet_Delete(MODEL_SET);
    return 0;
}
