/* Linux host only. Link the public header and release .so, never the Rust test library.
 * stdin: one batch name, a tab and one compact request per line (hotpath_readers.py).
 * Build a separate counting executable so that no allocator shim runs during timing. */
#define _POSIX_C_SOURCE 200809L
#include "persona_core.h"
#include <errno.h>
#include <inttypes.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>

#ifdef COUNT_ALLOC
/* glibc's System allocator entry points. Only count this thread inside a batch. */
extern void *__libc_malloc(size_t);
extern void *__libc_calloc(size_t, size_t);
extern void *__libc_realloc(void *, size_t);
extern void *__libc_memalign(size_t, size_t);
static _Thread_local int counting;
static _Thread_local uint64_t calls, bytes;
static void record(size_t size) {
    if (counting) {
        ++calls;
        bytes += size;
    }
}
void *malloc(size_t n) { record(n); return __libc_malloc(n); }
void *calloc(size_t n, size_t size) { record(n * size); return __libc_calloc(n, size); }
void *realloc(void *p, size_t n) { record(n); return __libc_realloc(p, n); }
int posix_memalign(void **p, size_t alignment, size_t n) {
    if (alignment < sizeof(void *) || (alignment & (alignment - 1))) return EINVAL;
    int saved = errno;
    record(n);
    void *result = __libc_memalign(alignment, n);
    errno = saved;
    if (!result) return ENOMEM;
    *p = result;
    return 0;
}
#else
static uint64_t clock_ns(void) {
    struct timespec now;
    if (clock_gettime(CLOCK_MONOTONIC, &now) != 0) abort();
    return (uint64_t)now.tv_sec * 1000000000 + (uint64_t)now.tv_nsec;
}
#endif

typedef PersonaCoreBytes (*Project)(const uint8_t *, size_t);
typedef struct { const char *name; Project project; } Reader;
#define READER(name) {#name, persona_core_project_ ## name}
static const Reader readers[] = {
#ifdef PROJECTION_BATCHES /* hotpath_projections.py */
    READER(approval_policy), READER(screen_link), READER(screen_video),
    READER(todo_writes), READER(comments), READER(map_tiles),
    READER(screen_tier_ladder), READER(screen_tier_signals), READER(screen_tier_policy),
    READER(meeting_echo), READER(meeting_transcription_problems), READER(capability_matrix),
    READER(speakers_align), READER(agent_highlights), READER(todo_push),
    READER(people_lookup_bounds), READER(main_chat_background), READER(onboard_presets),
    READER(preview_handoff), READER(plan_continuation), READER(persona_cards)
#else
    READER(session_info), READER(provider_import_link), READER(inbox_sources),
    READER(bot_sessions), READER(passed_up_cards), READER(chat_export),
    READER(due_groups), READER(attention_decay), READER(screen_input)
#endif
};

typedef struct { uint8_t *data; size_t size; } Request;
static void run(Project project, const Request *batch, size_t count, int replay) {
    for (size_t i = 0; i < count; ++i) {
        PersonaCoreBytes out = project(batch[i].data, batch[i].size);
        if (out.length > out.capacity || (out.length && !out.data)) abort();
        if (replay) {
            if (printf("%zu\n", out.length) < 0 ||
                (out.length && fwrite(out.data, 1, out.length, stdout) != out.length)) abort();
        } else if (!out.length) {
            abort();
        }
        persona_core_bytes_free(out);
    }
}

enum { WARM = 100, SAMPLES = 1000 };
static void measure(const Reader *reader, const char *name, const Request *batch, size_t count, int first) {
    Project project = reader->project;
    if (first) {
#ifdef COUNT_ALLOC
        calls = bytes = 0;
        counting = 1;
        run(project, batch, 1, 0);
        counting = 0;
        printf("cold_alloc,c11.%s,%" PRIu64 ",%" PRIu64 "\n", reader->name, calls, bytes);
#else
        uint64_t start = clock_ns();
        run(project, batch, 1, 0);
        uint64_t elapsed = clock_ns() - start;
        printf("cold_ns,c11.%s,%" PRIu64 "\n", reader->name, elapsed);
#endif
    }
    for (int i = 0; i < WARM; i++) run(project, batch, count, 0);
#ifdef COUNT_ALLOC
    calls = bytes = 0;
    counting = 1;
    for (int i = 0; i < SAMPLES; i++) run(project, batch, count, 0);
    counting = 0;
    if (!calls) abort(); /* Missing interposition must not look like an improvement. */
    printf("alloc,c11.%s,%d,%" PRIu64 ",%" PRIu64 "\n", name, SAMPLES, calls, bytes);
#else
    uint64_t ns[SAMPLES];
    for (int i = 0; i < SAMPLES; i++) {
        uint64_t start = clock_ns();
        run(project, batch, count, 0);
        ns[i] = clock_ns() - start;
    }
    printf("raw_ns,c11.%s,[", name);
    for (int i = 0; i < SAMPLES; i++) printf("%s%" PRIu64, i ? "," : "", ns[i]);
    puts("]");
#endif
}

int main(int argc, char **argv) {
    int replay = argc == 2 && !strcmp(argv[1], "--replay");
    if (argc != 1 && !replay) return 2;
    char *line = NULL, name[96] = {0};
    Request batch[512];
    size_t size = 0, count = 0, domains = 0;
    const Reader *reader = NULL;
    int first = 0;
    for (;;) {
        ssize_t n = getline(&line, &size, stdin);
        char *tab = n < 0 ? NULL : memchr(line, '\t', (size_t)n);
        if (n >= 0) {
            if (!tab || tab - line >= (ptrdiff_t)sizeof(name) || line[n - 1] != '\n') return 2;
            *tab = '\0';
        }
        if (count && (n < 0 || strcmp(name, line))) {
            measure(reader, name, batch, count, first);
            for (size_t i = 0; i < count; ++i) free(batch[i].data);
            count = 0;
        }
        if (n < 0) break;
        if (!count) {
            strcpy(name, line);
            const Reader *prior = reader;
            reader = NULL;
            for (size_t i = 0; i < sizeof(readers) / sizeof(*readers); i++) {
                size_t len = strlen(readers[i].name);
                if (!strncmp(name, readers[i].name, len) && name[len] == '.') reader = &readers[i];
            }
            if (!reader) return 2;
            first = prior != reader;
            domains += first;
        }
        Request request = {(uint8_t *)(tab + 1), (size_t)(line + n - 1 - (tab + 1))};
        if (replay) {
            run(reader->project, &request, 1, 1);
        } else {
            if (count == sizeof(batch) / sizeof(*batch)) return 2;
            batch[count] = (Request){malloc(request.size), request.size};
            if (!batch[count].data) return 2;
            memcpy(batch[count++].data, request.data, request.size);
        }
    }
    free(line);
    return !feof(stdin) || fflush(stdout) || !domains || (!replay && domains != sizeof(readers) / sizeof(*readers));
}
