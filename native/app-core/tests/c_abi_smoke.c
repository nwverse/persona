// An independently compiled C consumer of the checked-in C header (#8560, #8912, #9017, #9241).
//
// Beyond the original sort smoke, this client replays the unchanged spec fixtures through the real C ABI:
// sort's three iOS-derived held cases (#9033), answer + display_answer (15 + 9 cases), stream_chunks (21), turns (57 static cases with the checked-in current-iOS
// overlay applied here, never in the core), task_index (5 complete expected objects plus the background receipt), and
// viewed_images (ordinary post-overlay plus source-derived folded expected objects), and recents (all 11 conversation
// plus 10 setup complete expected objects, #9654). The sync-driver replay independently encodes bincode requests
// and complete expected replies from the JSON inputs and expectations; no Rust test helper supplies either side.
// Inbox compares all 65 results in ten files, including the deterministic tie extension and every search step.
// Needs You compares all 18 canonical Agents snapshots and the bot Home Chat subset from the counts sample,
// without applying the client-specific known differences.
// The stream_repair replay (22 fence + 19 marker/boundary + 39 table/boundary complete objects) mirrors the Apple
// Swift assertions and existing JNI-derived boundaries. The separate plain_open_fence replay (#9563) uses #9515's
// five explicit Apple assertions and 31 source-derived controls. Expectations are independently transcribed from Apple
// tests/source and that replay, never derived from the Rust output. Every object compares both `repaired` and `end`.
// JSON projections compare whole objects after canonical serialization (sorted keys, compact separators). The sync
// replay checks exact bytes, including every state field, ordered ticket, query pair and action.
// Malformed inputs must return an empty buffer and a deliberately wrong expectation must be detected, per domain.
//
// This is Linux host C ABI evidence only, not Swift importer, Apple ABI, NAPI, device or performance evidence.
#define _POSIX_C_SOURCE 200809L
#include <errno.h>
#include <math.h>
#include <unistd.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <zlib.h> /* The test host decodes the synthetic PNGs, never the library. */

#include "persona_core.h"

/* ---------- file and buffer helpers ---------- */

static void *read_file(const char *path, size_t *length) {
    FILE *file = fopen(path, "rb");
    if (!file) {
        fprintf(stderr, "open %s: %s\n", path, strerror(errno));
        return NULL;
    }
    if (fseek(file, 0, SEEK_END) != 0) {
        fclose(file);
        return NULL;
    }
    long end = ftell(file);
    if (end < 0 || fseek(file, 0, SEEK_SET) != 0) {
        fclose(file);
        return NULL;
    }
    size_t size = (size_t)end;
    unsigned char *data = malloc(size + 1);
    if (!data) {
        fclose(file);
        return NULL;
    }
    if (fread(data, 1, size, file) != size || ferror(file) || fclose(file) != 0) {
        free(data);
        return NULL;
    }
    data[size] = 0;
    *length = size;
    return data;
}

typedef struct {
    char *data;
    size_t length;
    size_t capacity;
    int failed;
} Buffer;

static void buf_reserve(Buffer *b, size_t extra) {
    if (b->failed) return;
    if (b->length + extra + 1 <= b->capacity) return;
    size_t capacity = b->capacity ? b->capacity : 64;
    while (capacity < b->length + extra + 1) capacity *= 2;
    char *data = realloc(b->data, capacity);
    if (!data) {
        b->failed = 1;
        return;
    }
    b->data = data;
    b->capacity = capacity;
}

static void buf_put(Buffer *b, const char *text, size_t length) {
    buf_reserve(b, length);
    if (b->failed) return;
    memcpy(b->data + b->length, text, length);
    b->length += length;
    b->data[b->length] = 0;
}

static void buf_str(Buffer *b, const char *text) { buf_put(b, text, strlen(text)); }
static void buf_char(Buffer *b, char c) { buf_put(b, &c, 1); }

static void buf_free(Buffer *b) {
    free(b->data);
    b->data = NULL;
    b->length = b->capacity = 0;
}

static char *jstrdup(const char *text) {
    size_t length = strlen(text);
    char *copy = malloc(length + 1);
    if (copy) memcpy(copy, text, length + 1);
    return copy;
}

/* ---------- JSON value model ---------- */

typedef enum { J_NULL, J_BOOL, J_NUMBER, J_STRING, J_ARRAY, J_OBJECT } JKind;

typedef struct JValue JValue;
typedef struct {
    char *key;
    JValue *value;
} JMember;

struct JValue {
    JKind kind;
    union {
        int boolean;
        struct { char *text; size_t length; } number; /* literal preserved byte for byte */
        struct { char *text; size_t length; } string; /* decoded UTF-8 */
        struct { JValue **items; size_t count; } array;
        struct { JMember *members; size_t count; } object;
    } u;
};

static void jfree(JValue *v) {
    if (!v) return;
    switch (v->kind) {
        case J_NUMBER:
        case J_STRING: free(v->u.string.text); break;
        case J_ARRAY:
            for (size_t i = 0; i < v->u.array.count; i++) jfree(v->u.array.items[i]);
            free(v->u.array.items);
            break;
        case J_OBJECT:
            for (size_t i = 0; i < v->u.object.count; i++) {
                free(v->u.object.members[i].key);
                jfree(v->u.object.members[i].value);
            }
            free(v->u.object.members);
            break;
        default: break;
    }
    free(v);
}

static JValue *jnew(JKind kind) {
    JValue *v = calloc(1, sizeof(*v));
    if (v) v->kind = kind;
    return v;
}

/* ---------- strict JSON parser (UTF-8 validated, \u escapes with surrogate pairs) ---------- */

typedef struct {
    const unsigned char *text;
    size_t length;
    size_t pos;
    int failed;
} Parser;

static void utf8_append(Buffer *b, unsigned cp) {
    char out[4];
    size_t n;
    if (cp < 0x80) { out[0] = (char)cp; n = 1; }
    else if (cp < 0x800) {
        out[0] = (char)(0xC0 | (cp >> 6));
        out[1] = (char)(0x80 | (cp & 0x3F));
        n = 2;
    } else if (cp < 0x10000) {
        out[0] = (char)(0xE0 | (cp >> 12));
        out[1] = (char)(0x80 | ((cp >> 6) & 0x3F));
        out[2] = (char)(0x80 | (cp & 0x3F));
        n = 3;
    } else {
        out[0] = (char)(0xF0 | (cp >> 18));
        out[1] = (char)(0x80 | ((cp >> 12) & 0x3F));
        out[2] = (char)(0x80 | ((cp >> 6) & 0x3F));
        out[3] = (char)(0x80 | (cp & 0x3F));
        n = 4;
    }
    buf_put(b, out, n);
}

/* Validates one UTF-8 sequence at p (length remaining); returns its byte length or 0 when invalid. */
static size_t utf8_sequence(const unsigned char *p, size_t length) {
    if (!length) return 0;
    unsigned char c = p[0];
    if (c < 0x80) return 1;
    size_t n;
    unsigned cp;
    if ((c & 0xE0) == 0xC0) { n = 2; cp = c & 0x1F; }
    else if ((c & 0xF0) == 0xE0) { n = 3; cp = c & 0x0F; }
    else if ((c & 0xF8) == 0xF0) { n = 4; cp = c & 0x07; }
    else return 0;
    if (length < n) return 0;
    for (size_t i = 1; i < n; i++) {
        if ((p[i] & 0xC0) != 0x80) return 0;
        cp = (cp << 6) | (p[i] & 0x3F);
    }
    if ((n == 2 && cp < 0x80) || (n == 3 && cp < 0x800) || (n == 4 && cp < 0x10000)) return 0;
    if (cp > 0x10FFFF || (cp >= 0xD800 && cp <= 0xDFFF)) return 0;
    return n;
}

static int hex4(Parser *p, unsigned *out) {
    if (p->pos + 4 > p->length) return 0;
    unsigned value = 0;
    for (int i = 0; i < 4; i++) {
        unsigned char c = p->text[p->pos++];
        value <<= 4;
        if (c >= '0' && c <= '9') value |= (unsigned)(c - '0');
        else if (c >= 'a' && c <= 'f') value |= (unsigned)(c - 'a' + 10);
        else if (c >= 'A' && c <= 'F') value |= (unsigned)(c - 'A' + 10);
        else return 0;
    }
    *out = value;
    return 1;
}

static int parse_string_raw(Parser *p, char **out, size_t *out_length) {
    if (p->pos >= p->length || p->text[p->pos] != '"') return 0;
    p->pos++;
    Buffer b = {0};
    while (p->pos < p->length) {
        unsigned char c = p->text[p->pos];
        if (c == '"') {
            p->pos++;
            if (b.failed) { buf_free(&b); return 0; }
            if (!b.data) { buf_reserve(&b, 0); if (b.failed) return 0; b.data[0] = 0; }
            *out = b.data;
            *out_length = b.length;
            return 1;
        }
        if (c == '\\') {
            p->pos++;
            if (p->pos >= p->length) break;
            unsigned char esc = p->text[p->pos++];
            switch (esc) {
                case '"': buf_char(&b, '"'); break;
                case '\\': buf_char(&b, '\\'); break;
                case '/': buf_char(&b, '/'); break;
                case 'b': buf_char(&b, '\b'); break;
                case 'f': buf_char(&b, '\f'); break;
                case 'n': buf_char(&b, '\n'); break;
                case 'r': buf_char(&b, '\r'); break;
                case 't': buf_char(&b, '\t'); break;
                case 'u': {
                    unsigned cp;
                    if (!hex4(p, &cp)) goto fail;
                    if (cp >= 0xD800 && cp <= 0xDBFF) {
                        if (p->pos + 2 > p->length || p->text[p->pos] != '\\' || p->text[p->pos + 1] != 'u') goto fail;
                        p->pos += 2;
                        unsigned low;
                        if (!hex4(p, &low) || low < 0xDC00 || low > 0xDFFF) goto fail;
                        cp = 0x10000 + ((cp - 0xD800) << 10) + (low - 0xDC00);
                    } else if (cp >= 0xDC00 && cp <= 0xDFFF) {
                        goto fail; /* unpaired low surrogate */
                    }
                    utf8_append(&b, cp);
                    break;
                }
                default: goto fail;
            }
            if (b.failed) goto fail;
            continue;
        }
        if (c < 0x20) goto fail; /* raw control characters are not valid JSON */
        size_t n = utf8_sequence(p->text + p->pos, p->length - p->pos);
        if (!n) goto fail;
        buf_put(&b, (const char *)(p->text + p->pos), n);
        p->pos += n;
        if (b.failed) goto fail;
        continue;
    fail:
        buf_free(&b);
        return 0;
    }
    buf_free(&b);
    return 0;
}

static void skip_ws(Parser *p) {
    while (p->pos < p->length) {
        unsigned char c = p->text[p->pos];
        if (c != ' ' && c != '\t' && c != '\n' && c != '\r') return;
        p->pos++;
    }
}

static JValue *parse_value(Parser *p, int depth);

static JValue *parse_number(Parser *p) {
    size_t start = p->pos;
    if (p->pos < p->length && p->text[p->pos] == '-') p->pos++;
    if (p->pos >= p->length) return NULL;
    if (p->text[p->pos] == '0') p->pos++;
    else if (p->text[p->pos] >= '1' && p->text[p->pos] <= '9') {
        while (p->pos < p->length && p->text[p->pos] >= '0' && p->text[p->pos] <= '9') p->pos++;
    } else return NULL;
    if (p->pos < p->length && p->text[p->pos] == '.') {
        p->pos++;
        if (p->pos >= p->length || p->text[p->pos] < '0' || p->text[p->pos] > '9') return NULL;
        while (p->pos < p->length && p->text[p->pos] >= '0' && p->text[p->pos] <= '9') p->pos++;
    }
    if (p->pos < p->length && (p->text[p->pos] == 'e' || p->text[p->pos] == 'E')) {
        p->pos++;
        if (p->pos < p->length && (p->text[p->pos] == '+' || p->text[p->pos] == '-')) p->pos++;
        if (p->pos >= p->length || p->text[p->pos] < '0' || p->text[p->pos] > '9') return NULL;
        while (p->pos < p->length && p->text[p->pos] >= '0' && p->text[p->pos] <= '9') p->pos++;
    }
    JValue *v = jnew(J_NUMBER);
    if (!v) return NULL;
    size_t length = p->pos - start;
    v->u.number.text = malloc(length + 1);
    if (!v->u.number.text) { jfree(v); return NULL; }
    memcpy(v->u.number.text, p->text + start, length);
    v->u.number.text[length] = 0;
    v->u.number.length = length;
    return v;
}

static JValue *parse_array(Parser *p, int depth) {
    p->pos++; /* '[' */
    JValue *v = jnew(J_ARRAY);
    if (!v) return NULL;
    skip_ws(p);
    if (p->pos < p->length && p->text[p->pos] == ']') { p->pos++; return v; }
    for (;;) {
        JValue *item = parse_value(p, depth + 1);
        if (!item) { jfree(v); return NULL; }
        JValue **items = realloc(v->u.array.items, (v->u.array.count + 1) * sizeof(*items));
        if (!items) { jfree(item); jfree(v); return NULL; }
        v->u.array.items = items;
        v->u.array.items[v->u.array.count++] = item;
        skip_ws(p);
        if (p->pos >= p->length) { jfree(v); return NULL; }
        if (p->text[p->pos] == ',') { p->pos++; continue; }
        if (p->text[p->pos] == ']') { p->pos++; return v; }
        jfree(v);
        return NULL;
    }
}

static JValue *parse_object(Parser *p, int depth) {
    p->pos++; /* '{' */
    JValue *v = jnew(J_OBJECT);
    if (!v) return NULL;
    skip_ws(p);
    if (p->pos < p->length && p->text[p->pos] == '}') { p->pos++; return v; }
    for (;;) {
        skip_ws(p);
        char *key = NULL;
        size_t key_length = 0;
        if (!parse_string_raw(p, &key, &key_length)) { jfree(v); return NULL; }
        /* Object lookup uses C strings. Reject keys that would alias a manifest name. */
        if (memchr(key, 0, key_length)) { free(key); jfree(v); return NULL; }
        skip_ws(p);
        if (p->pos >= p->length || p->text[p->pos] != ':') { free(key); jfree(v); return NULL; }
        p->pos++;
        JValue *member = parse_value(p, depth + 1);
        if (!member) { free(key); jfree(v); return NULL; }
        JMember *members = realloc(v->u.object.members, (v->u.object.count + 1) * sizeof(*members));
        if (!members) { free(key); jfree(member); jfree(v); return NULL; }
        v->u.object.members = members;
        v->u.object.members[v->u.object.count].key = key;
        v->u.object.members[v->u.object.count].value = member;
        v->u.object.count++;
        skip_ws(p);
        if (p->pos >= p->length) { jfree(v); return NULL; }
        if (p->text[p->pos] == ',') { p->pos++; continue; }
        if (p->text[p->pos] == '}') { p->pos++; return v; }
        jfree(v);
        return NULL;
    }
}

static JValue *parse_value(Parser *p, int depth) {
    if (depth > 200) return NULL;
    skip_ws(p);
    if (p->pos >= p->length) return NULL;
    unsigned char c = p->text[p->pos];
    if (c == '{') return parse_object(p, depth);
    if (c == '[') return parse_array(p, depth);
    if (c == '"') {
        JValue *v = jnew(J_STRING);
        if (!v) return NULL;
        if (!parse_string_raw(p, &v->u.string.text, &v->u.string.length)) { jfree(v); return NULL; }
        return v;
    }
    if (c == 't' && p->pos + 4 <= p->length && memcmp(p->text + p->pos, "true", 4) == 0) {
        p->pos += 4;
        JValue *v = jnew(J_BOOL);
        if (v) v->u.boolean = 1;
        return v;
    }
    if (c == 'f' && p->pos + 5 <= p->length && memcmp(p->text + p->pos, "false", 5) == 0) {
        p->pos += 5;
        return jnew(J_BOOL);
    }
    if (c == 'n' && p->pos + 4 <= p->length && memcmp(p->text + p->pos, "null", 4) == 0) {
        p->pos += 4;
        return jnew(J_NULL);
    }
    return parse_number(p);
}

static JValue *json_parse(const void *text, size_t length) {
    Parser p = { text, length, 0, 0 };
    JValue *v = parse_value(&p, 0);
    if (!v) return NULL;
    skip_ws(&p);
    if (p.pos != p.length) { jfree(v); return NULL; }
    return v;
}

/* ---------- accessors ---------- */

static JValue *jget(const JValue *v, const char *key) {
    if (!v || v->kind != J_OBJECT) return NULL;
    for (size_t i = 0; i < v->u.object.count; i++) {
        if (strcmp(v->u.object.members[i].key, key) == 0) return v->u.object.members[i].value;
    }
    return NULL;
}

static const char *jstr(const JValue *v) { return v && v->kind == J_STRING ? v->u.string.text : NULL; }

static int jbool(const JValue *v, int *out) {
    if (!v || v->kind != J_BOOL) return 0;
    *out = v->u.boolean;
    return 1;
}

static int jint(const JValue *v, long *out) {
    if (!v || v->kind != J_NUMBER) return 0;
    char *end = NULL;
    errno = 0;
    long value = strtol(v->u.number.text, &end, 10);
    if (errno || !end || *end) return 0;
    *out = value;
    return 1;
}

static size_t jcount(const JValue *v) {
    if (!v) return 0;
    if (v->kind == J_ARRAY) return v->u.array.count;
    if (v->kind == J_OBJECT) return v->u.object.count;
    return 0;
}

static JValue *jat(const JValue *v, size_t index) {
    return v && v->kind == J_ARRAY && index < v->u.array.count ? v->u.array.items[index] : NULL;
}

/* ---------- builders (for the overlay and the conditional expected shapes) ---------- */

static JValue *jstring(const char *text) {
    JValue *v = jnew(J_STRING);
    if (!v) return NULL;
    size_t length = strlen(text);
    v->u.string.text = malloc(length + 1);
    if (!v->u.string.text) { jfree(v); return NULL; }
    memcpy(v->u.string.text, text, length + 1);
    v->u.string.length = length;
    return v;
}

static JValue *jbool_value(int value) {
    JValue *v = jnew(J_BOOL);
    if (v) v->u.boolean = value;
    return v;
}

static JValue *jnumber(long value) {
    char text[32];
    snprintf(text, sizeof(text), "%ld", value);
    JValue *v = jnew(J_NUMBER);
    if (!v) return NULL;
    size_t length = strlen(text);
    v->u.number.text = malloc(length + 1);
    if (!v->u.number.text) { jfree(v); return NULL; }
    memcpy(v->u.number.text, text, length + 1);
    v->u.number.length = length;
    return v;
}

static void jpush(JValue *array, JValue *value) {
    if (!array || array->kind != J_ARRAY || !value) { jfree(value); return; }
    JValue **items = realloc(array->u.array.items, (array->u.array.count + 1) * sizeof(*items));
    if (!items) { jfree(value); return; }
    array->u.array.items = items;
    array->u.array.items[array->u.array.count++] = value;
}

static JValue *jclone(const JValue *v) {
    if (!v) return NULL;
    JValue *copy = jnew(v->kind);
    if (!copy) return NULL;
    switch (v->kind) {
        case J_BOOL: copy->u.boolean = v->u.boolean; return copy;
        case J_NUMBER: {
            copy->u.number.text = malloc(v->u.number.length + 1);
            if (!copy->u.number.text) { jfree(copy); return NULL; }
            memcpy(copy->u.number.text, v->u.number.text, v->u.number.length + 1);
            copy->u.number.length = v->u.number.length;
            return copy;
        }
        case J_STRING: {
            copy->u.string.text = malloc(v->u.string.length + 1);
            if (!copy->u.string.text) { jfree(copy); return NULL; }
            memcpy(copy->u.string.text, v->u.string.text, v->u.string.length + 1);
            copy->u.string.length = v->u.string.length;
            return copy;
        }
        case J_ARRAY:
            for (size_t i = 0; i < v->u.array.count; i++) {
                JValue *item = jclone(v->u.array.items[i]);
                if (!item) { jfree(copy); return NULL; }
                JValue **items = realloc(copy->u.array.items, (copy->u.array.count + 1) * sizeof(*items));
                if (!items) { jfree(item); jfree(copy); return NULL; }
                copy->u.array.items = items;
                copy->u.array.items[copy->u.array.count++] = item;
            }
            return copy;
        case J_OBJECT:
            for (size_t i = 0; i < v->u.object.count; i++) {
                JValue *member = jclone(v->u.object.members[i].value);
                char *key = jstrdup(v->u.object.members[i].key);
                if (!member || !key) { jfree(member); free(key); jfree(copy); return NULL; }
                JMember *members = realloc(copy->u.object.members, (copy->u.object.count + 1) * sizeof(*members));
                if (!members) { free(key); jfree(member); jfree(copy); return NULL; }
                copy->u.object.members = members;
                copy->u.object.members[copy->u.object.count].key = key;
                copy->u.object.members[copy->u.object.count].value = member;
                copy->u.object.count++;
            }
            return copy;
        default: return copy;
    }
}

/* Replaces the member when the key exists, otherwise appends it. */
static int jset(JValue *object, const char *key, JValue *value) {
    if (!object || object->kind != J_OBJECT || !value) { jfree(value); return 0; }
    for (size_t i = 0; i < object->u.object.count; i++) {
        if (strcmp(object->u.object.members[i].key, key) == 0) {
            jfree(object->u.object.members[i].value);
            object->u.object.members[i].value = value;
            return 1;
        }
    }
    char *copy = jstrdup(key);
    if (!copy) { jfree(value); return 0; }
    JMember *members = realloc(object->u.object.members, (object->u.object.count + 1) * sizeof(*members));
    if (!members) { free(copy); jfree(value); return 0; }
    object->u.object.members = members;
    object->u.object.members[object->u.object.count].key = copy;
    object->u.object.members[object->u.object.count].value = value;
    object->u.object.count++;
    return 1;
}

/* ---------- canonical serialization: sorted object keys, compact separators ---------- */

static void write_json_string(Buffer *b, const char *text, size_t length) {
    buf_char(b, '"');
    size_t i = 0;
    while (i < length) {
        unsigned char c = (unsigned char)text[i];
        if (c == '"') { buf_str(b, "\\\""); i++; }
        else if (c == '\\') { buf_str(b, "\\\\"); i++; }
        else if (c == '\b') { buf_str(b, "\\b"); i++; }
        else if (c == '\f') { buf_str(b, "\\f"); i++; }
        else if (c == '\n') { buf_str(b, "\\n"); i++; }
        else if (c == '\r') { buf_str(b, "\\r"); i++; }
        else if (c == '\t') { buf_str(b, "\\t"); i++; }
        else if (c < 0x20) {
            char escape[7];
            snprintf(escape, sizeof(escape), "\\u%04x", c);
            buf_str(b, escape);
            i++;
        } else {
            size_t n = utf8_sequence((const unsigned char *)text + i, length - i);
            if (!n) { b->failed = 1; return; }
            buf_put(b, text + i, n);
            i += n;
        }
    }
    buf_char(b, '"');
}

static int member_compare(const void *a, const void *b) {
    const JMember *ma = a, *mb = b;
    return strcmp(ma->key, mb->key);
}

static void write_json(Buffer *b, const JValue *v, int canonical) {
    if (b->failed) return;
    switch (v->kind) {
        case J_NULL: buf_str(b, "null"); return;
        case J_BOOL: buf_str(b, v->u.boolean ? "true" : "false"); return;
        case J_NUMBER: buf_put(b, v->u.number.text, v->u.number.length); return;
        case J_STRING: write_json_string(b, v->u.string.text, v->u.string.length); return;
        case J_ARRAY:
            buf_char(b, '[');
            for (size_t i = 0; i < v->u.array.count; i++) {
                if (i) buf_char(b, ',');
                write_json(b, v->u.array.items[i], canonical);
            }
            buf_char(b, ']');
            return;
        case J_OBJECT: {
            buf_char(b, '{');
            JMember *sorted = NULL;
            if (canonical && v->u.object.count) {
                sorted = malloc(v->u.object.count * sizeof(*sorted));
                if (!sorted) { b->failed = 1; return; }
                memcpy(sorted, v->u.object.members, v->u.object.count * sizeof(*sorted));
                qsort(sorted, v->u.object.count, sizeof(*sorted), member_compare);
            }
            const JMember *members = canonical ? sorted : v->u.object.members;
            for (size_t i = 0; i < v->u.object.count; i++) {
                if (i) buf_char(b, ',');
                write_json_string(b, members[i].key, strlen(members[i].key));
                buf_char(b, ':');
                write_json(b, members[i].value, canonical);
            }
            free(sorted);
            buf_char(b, '}');
            return;
        }
    }
}

static void write_canonical(Buffer *b, const JValue *v) { write_json(b, v, 1); }

/* Deep semantic equality: object key order is insignificant, array order and every scalar are exact. */
static int jequal(const JValue *a, const JValue *b) {
    Buffer ba = {0}, bb = {0};
    write_canonical(&ba, a);
    write_canonical(&bb, b);
    int equal = !ba.failed && !bb.failed && ba.length == bb.length
        && (ba.length == 0 || memcmp(ba.data, bb.data, ba.length) == 0);
    buf_free(&ba);
    buf_free(&bb);
    return equal;
}

/* ---------- replay plumbing ---------- */

static int failures = 0;

static void fail(const char *domain, const char *name, const char *why) {
    fprintf(stderr, "FAIL %s/%s: %s\n", domain, name, why);
    failures++;
}

/* Exact-name manifest assertion, the same boundary the Kotlin replays assert: a case added, dropped or renamed in the
 * fixture without updating this client is a failure, never a silent skip. */
static int manifest_has(const char *const *manifest, size_t count, const char *name) {
    for (size_t i = 0; i < count; i++) {
        if (strcmp(manifest[i], name) == 0) return 1;
    }
    return 0;
}

typedef PersonaCoreBytes (*Projection)(const uint8_t *, size_t);

/* Runs one projection on the case's `input` member and returns the parsed result (NULL on empty output). */
static JValue *project_case(Projection projection, const JValue *input) {
    if (!input) return NULL;
    Buffer encoded = {0};
    /* Both chat readers need tool arguments in wire order, not canonical comparison order. */
    write_json(&encoded, input, projection != persona_core_project_chat_search && projection != persona_core_project_chat_export);
    if (encoded.failed) { buf_free(&encoded); return NULL; }
    PersonaCoreBytes result = projection((const uint8_t *)encoded.data, encoded.length);
    JValue *parsed = NULL;
    if (result.data && result.length) parsed = json_parse(result.data, result.length);
    persona_core_bytes_free(result);
    buf_free(&encoded);
    return parsed;
}

static JValue *load_json(const char *path) {
    size_t length = 0;
    void *text = read_file(path, &length);
    if (!text) return NULL;
    JValue *v = json_parse(text, length);
    free(text);
    return v;
}

static void expect_empty(Projection projection, const char *domain, const char *label, const char *input) {
    PersonaCoreBytes result = projection((const uint8_t *)input, strlen(input));
    if (result.data || result.length || result.capacity) fail(domain, label, "malformed input did not return an empty buffer");
    persona_core_bytes_free(result);
}

/* ---------- sort (empty-list smoke plus the iOS-derived held-row projections) ---------- */

static int check_sort(const char *fixtures) {
    char path[4096];
    snprintf(path, sizeof(path), "%s/sort/filters.json", fixtures);
    JValue *doc = load_json(path);
    JValue *cases = jget(doc, "cases");
    const JValue *found = NULL;
    for (size_t i = 0; i < jcount(cases); i++) {
        const JValue *c = jat(cases, i);
        if (jstr(jget(c, "name")) && strcmp(jstr(jget(c, "name")), "empty_list") == 0) found = c;
    }
    if (!found) { fail("sort", "empty_list", "case not found"); jfree(doc); return 1; }
    JValue *actual = project_case(persona_core_project_sort, jget(found, "input"));
    if (!actual || !jequal(actual, jget(found, "expected"))) fail("sort", "empty_list", "projection differs from the fixture");
    jfree(actual);
    jfree(doc);

    static const char *const manifest[] = {
        "held_quiet_row_keeps_unread_state_section", "held_quiet_space_stays_active", "held_row_stays_out_of_quiet_idle_fold",
        "held_set_rows_keep_unread_section_by_status", "held_set_just_finished_keeps_its_section",
        "held_set_quiet_space_stays_active", "held_set_unread_filter_by_status",
        "held_set_rows_that_move_on", "held_set_machine_section_shows_read_rows",
    };
    snprintf(path, sizeof(path), "%s/sort/held.json", fixtures);
    doc = load_json(path);
    cases = jget(doc, "cases");
    if (jcount(cases) != sizeof(manifest) / sizeof(manifest[0])) {
        fail("sort", "held manifest", "exact held case count differs"); jfree(doc); return 1;
    }
    for (size_t i = 0; i < sizeof(manifest) / sizeof(manifest[0]); i++) {
        const JValue *c = jat(cases, i);
        const char *name = jstr(jget(c, "name"));
        if (!name || !manifest_has(manifest, sizeof(manifest) / sizeof(manifest[0]), name)) {
            fail("sort", "held manifest", "added, dropped or renamed held case"); continue;
        }
        actual = project_case(persona_core_project_sort, jget(c, "input"));
        if (!actual || !jequal(actual, jget(c, "expected"))) fail("sort", name, "projection differs from the iOS-derived fixture");
        jfree(actual);
    }
    jfree(doc);
    expect_empty(persona_core_project_sort, "sort", "wrong_schema", "{\"invalid\":true}");
    expect_empty(persona_core_project_sort, "sort", "invalid_json", "{\"sessions\":[}");
    expect_empty(persona_core_project_sort, "sort", "empty", "");
    return 0;
}

/* ---------- stream_chunks ---------- */

static const char *const stream_manifest[] = {
    "blank_line_at_end_is_not_cut_yet",
    "carriage_return_is_not_a_line_separator",
    "consecutive_blank_lines_keep_their_newline",
    "crlf_carriage_return_is_not_a_blank_line",
    "crlf_fence_is_not_recognized",
    "cuts_after_blank_line_once_next_block_starts",
    "empty_input",
    "indented_fence_preserves_original_spaces",
    "inline_backticks_do_not_open_a_fence",
    "keeps_indented_continuation_with_block",
    "language_suffixed_line_does_not_close_fence",
    "leading_blank_line_can_finish_an_empty_block",
    "longer_fence_ignores_shorter_inner_closer",
    "never_cuts_inside_code_fence",
    "non_ascii_space_is_not_raw_indentation",
    "prewarm_uses_the_tail",
    "reassembles_full_text",
    "space_padded_separator_is_omitted",
    "tab_indented_continuation_stays_with_block",
    "tilde_fence_requires_tilde_closer",
    "unclosed_fence_keeps_remainder_in_tail",
};

static void check_stream(const char *fixtures) {
    char path[4096];
    snprintf(path, sizeof(path), "%s/stream-chunks/split.json", fixtures);
    JValue *doc = load_json(path);
    if (!doc) { fail("stream_chunks", "split.json", "cannot load fixture"); return; }
    JValue *cases = jget(doc, "cases");
    size_t total = jcount(cases);
    if (total != 21) fail("stream_chunks", "manifest", "expected exactly 21 cases");
    size_t replayed = 0;
    for (size_t i = 0; i < total; i++) {
        const JValue *c = jat(cases, i);
        const char *name = jstr(jget(c, "name"));
        if (!name) { fail("stream_chunks", "case", "missing name"); continue; }
        if (!manifest_has(stream_manifest, 21, name)) fail("stream_chunks", name, "case is not in the exact manifest");
        JValue *actual = project_case(persona_core_project_stream_chunks, jget(c, "input"));
        if (!actual) { fail("stream_chunks", name, "empty projection"); continue; }
        if (!jequal(actual, jget(c, "expected"))) {
            fail("stream_chunks", name, "complete {done, tail} object differs from the unchanged fixture");
        } else {
            replayed++;
        }
        /* A deliberately wrong expectation must be detected by this same comparison. */
        if (i == 0) {
            JValue *wrong = jnew(J_OBJECT);
            jset(wrong, "done", jnew(J_ARRAY));
            jset(wrong, "tail", jstring("wrong"));
            if (jequal(actual, wrong)) fail("stream_chunks", name, "a wrong expected object compared equal");
            jfree(wrong);
        }
        jfree(actual);
    }
    if (replayed != 21) fail("stream_chunks", "manifest", "not all 21 cases matched");
    expect_empty(persona_core_project_stream_chunks, "stream_chunks", "wrong_schema", "{\"invalid\":true}");
    expect_empty(persona_core_project_stream_chunks, "stream_chunks", "invalid_json", "not JSON");
    jfree(doc);
    printf("c-abi: stream_chunks %zu/21 complete expected objects\n", replayed);
}

/* ---------- stream_repair ---------- */

/* The Apple StreamRepairTests assertions and existing JNI-derived boundaries are independently transcribed from
 * apple/Packages/PersonaKit/Tests/PersonaKitTests/StreamRepairTests.swift, its StreamRepair.swift implementation and
 * StreamRepairBindingFixtureTest, never from Rust output. `prefix` is JNI-derived, not an Apple test assertion.
 * Every case carries the complete {repaired, end} object. Apple test assertions are named where they directly apply;
 * source-derived end values and the JNI whitespace/digit boundaries are not presented as executed Apple assertions. */
typedef struct {
    const char *input;
    const char *repaired;
    const char *end;
    const char *source;
} RepairCase;

static JValue *repair_input(const char *text) {
    JValue *input = jnew(J_OBJECT);
    jset(input, "text", jstring(text));
    return input;
}

static JValue *repair_expected(const char *repaired, const char *end) {
    JValue *expected = jnew(J_OBJECT);
    jset(expected, "repaired", jstring(repaired));
    jset(expected, "end", jstring(end));
    return expected;
}

static void expect_different_repair_object(JValue *actual, JValue *wrong, const char *surface, const char *mutation) {
    if (!actual || !wrong || jequal(actual, wrong)) fail("stream_repair", surface, mutation);
    jfree(wrong);
}

static size_t replay_complete_repairs(const RepairCase *cases, size_t count, const char *surface) {
    size_t matched = 0;
    for (size_t i = 0; i < count; i++) {
        JValue *input = repair_input(cases[i].input);
        JValue *actual = project_case(persona_core_project_stream_repair, input);
        JValue *expected = repair_expected(cases[i].repaired, cases[i].end);
        if (!input || !expected || jcount(expected) != 2 || !actual) {
            fail("stream_repair", cases[i].source, "empty projection or incomplete expected object");
        } else if (!jequal(actual, expected)) {
            fail("stream_repair", cases[i].source, "complete {repaired, end} object differs");
        } else {
            matched++;
        }
        if (i == 0 && actual && expected) {
            JValue *wrong_end = jclone(expected);
            jset(wrong_end, "end", jstring("not-an-end"));
            expect_different_repair_object(actual, wrong_end, surface, "wrong end compared equal");

            JValue *wrong_repaired = jclone(expected);
            jset(wrong_repaired, "repaired", jstring("deliberately wrong repaired text"));
            expect_different_repair_object(actual, wrong_repaired, surface, "wrong repaired compared equal");

            JValue *extra_field = jclone(expected);
            jset(extra_field, "extra", jnew(J_BOOL));
            expect_different_repair_object(actual, extra_field, surface, "extra field compared equal");
        }
        jfree(expected);
        jfree(actual);
        jfree(input);
    }
    return matched;
}

static void check_stream_repair(void) {
    /* 22 fence expectations (21 repair inputs plus the additional `let a` end input); prefix is JNI-derived. */
    static const RepairCase fence[] = {
        {"text\n```ts\nconst a", "text\n```ts\nconst a\n```", "code", "closesAnOpenCodeFenceWithItsOwnMarker"},
        {"~~~~\nx\n", "~~~~\nx\n~~~~", "code", "closesAnOpenCodeFenceWithItsOwnMarker"},
        {"```\na\n```\ndone", "```\na\n```\ndone", "text", "closesAnOpenCodeFenceWithItsOwnMarker"},
        {"看这段：\n```swi", "看这段：\n", "code", "holdsAFencesOpeningLineBackUntilItsInfoStringIsWhole"},
        {"```mermaid", "", "code", "holdsAFencesOpeningLineBackUntilItsInfoStringIsWhole"},
        {"看这段：\n```swift\n", "看这段：\n```swift\n```", "code", "holdsAFencesOpeningLineBackUntilItsInfoStringIsWhole"},
        {"```\nlet a = 1\n``", "```\nlet a = 1\n```", "code", "holdsAHalfWrittenClosingRunBack"},
        {"````\nx\n```", "````\nx\n````", "code", "holdsAHalfWrittenClosingRunBack"},
        {"````\nx\n```\n", "````\nx\n```\n````", "code", "holdsAHalfWrittenClosingRunBack"},
        {"prefix\n````\nx\n```\n", "prefix\n````\nx\n```\n````", "code", "JNI-derived prefix + partial closer"},
        {"```\n**x [a](b", "```\n**x [a](b\n```", "code", "changesNothingInsideAFenceButItsEnd"},
        {"```\n-", "```\n-\n```", "code", "changesNothingInsideAFenceButItsEnd"},
        {"1. 安装依赖：\n\n   ```bash\n   npm install", "1. 安装依赖：\n\n   ```bash\n   npm install\n   ```", "code", "closesAFenceInTheListItemItOpenedIn"},
        {"1. 安装依赖：\n   ```bash\n   npm install\n", "1. 安装依赖：\n   ```bash\n   npm install\n   ```", "code", "closesAFenceInTheListItemItOpenedIn"},
        {"- 运行：\n  ~~~\n  make", "- 运行：\n  ~~~\n  make\n  ~~~", "code", "closesAFenceInTheListItemItOpenedIn"},
        {"- 运行：\n  ```\n  make\n  ``", "- 运行：\n  ```\n  make\n  ```", "code", "closesAFenceInTheListItemItOpenedIn"},
        {"```\na\n  ", "```\na\n```", "code", "leavesOutALineOfOnlyIndentationSoFar"},
        {"这是 **重要", "这是 **重要**", "text", "closesWhatTheGrowingLineLeavesOpen (#9286)"},
        {"```swift\nlet a\n```", "```swift\nlet a\n```", "code", "tellsWhereTheTextEnds"},
        {"```swift\nlet a\n```\n", "```swift\nlet a\n```\n", "text", "tellsWhereTheTextEnds"},
        {"```swift\nlet a", "```swift\nlet a\n```", "code", "tellsWhereTheTextEnds"},
        {"", "", "text", "tellsWhereTheTextEnds"},
    };
    /* 14 original marker expectations plus five existing JNI digit / leading-blank-line boundaries. */
    static const RepairCase marker[] = {
        {"- 第一项\n-", "- 第一项\n", "text", "Apple markersOnly"},
        {"- 第一项\n- ", "- 第一项\n", "text", "Apple markersOnly"},
        {"1. 第一步\n2.", "1. 第一步\n", "text", "Apple markersOnly"},
        {"1. 第一步\n12", "1. 第一步\n", "text", "Apple markersOnly"},
        {"正文\n##", "正文\n", "text", "Apple markersOnly"},
        {"正文\n>", "正文\n", "text", "Apple markersOnly"},
        {"标题\n---", "标题\n", "text", "Apple markersOnly"},
        {"- [ ]", "", "text", "Apple markersOnly"},
        {"**", "", "text", "Apple markersOnly"},
        {"- 第", "- 第", "text", "Apple markersOnly control"},
        {"2026年", "2026年", "text", "Apple markersOnly control"},
        {"1.5 倍", "1.5 倍", "text", "Apple markersOnly control"},
        {"-\n", "-\n", "text", "leavesALineThatHasEnded"},
        {"正文\n---\n", "正文\n---\n", "text", "existing JNI ended-line control"},
        {"1234567890", "1234567890", "text", "existing JNI ten-digit boundary"},
        {"- 12", "- 12", "text", "existing JNI marker-prefixed digits"},
        {"\xef\xbc\x91\xef\xbc\x92", "\xef\xbc\x91\xef\xbc\x92", "text", "existing JNI full-width digits"},
        {"\n-", "\n", "text", "existing JNI leading blank line"},
        {"\n##", "\n", "text", "existing JNI leading blank line"},
    };
    /* 22 Apple table-repair expectations from holdsATablesHalfWrittenLastRowBack, givesATableHeaderItsDelimiterRowEarly,
     * findsATableRightUnderAParagraphLine, keepsATableInTheListItemItIsIn and findsNoTableInALazyLine, plus the
     * existing JNI/Foundation .whitespaces boundaries and the matching paragraph-separator boundary. */
#define TABLE_HEAD "| 文件 | 改动 |\n| --- | --- |\n| a.swift | 刷新 |\n"
    static const RepairCase table[] = {
        {TABLE_HEAD "| b.swi", TABLE_HEAD, "table", "half-written last row"},
        {TABLE_HEAD "| b.swift | 超时 |\n", TABLE_HEAD "| b.swift | 超时 |\n", "table", "finished last row"},
        {"| 文件 | 改", "| 文件 | 改", "text", "unfinished header"},
        {"Use a | b\n| not a table", "Use a | b\n| not a table", "text", "pipe in prose"},
        {"| 文件 | 改动 |\n", "| 文件 | 改动 |\n| --- | --- |", "table", "early delimiter"},
        {"| a | b |\n| --", "| a | b |\n| --- | --- |", "table", "partial delimiter"},
        {"| a | b |\n|", "| a | b |\n| --- | --- |", "table", "partial delimiter"},
        {"## 结果\n| a | b | c |\n", "## 结果\n| a | b | c |\n| --- | --- | --- |", "table", "heading + header"},
        {"| a | b |\n| :-- | --: |", "| a | b |\n| :-- | --: |", "table", "aligned delimiter"},
        {"| 不是表格\n", "| 不是表格\n", "text", "prose pipe row"},
        {"| x |\n| a | b |\n", "| x |\n| a | b |\n", "text", "pipe row under pipe row"},
        {"**结果：**\n| a | b |\n", "**结果：**\n| a | b |\n| --- | --- |", "table", "paragraph + header"},
        {"**结果：**\n| a | b |\n| --", "**结果：**\n| a | b |\n| --- | --- |", "table", "paragraph + delimiter"},
        {"**结果：**\n| a | b |\n| --- | --- |\n| 1", "**结果：**\n| a | b |\n| --- | --- |\n", "table", "Apple repair/end"},
        {"- 项\n\n  | a | b |\n", "- 项\n\n  | a | b |\n  | --- | --- |", "table", "Apple list table/end"},
        {"1. 项\n   | a | b |\n   | -", "1. 项\n   | a | b |\n   | --- | --- |", "table", "ordered list table"},
        {"- 项\n  | a | b |\n  | --- | --- |\n  | 1", "- 项\n  | a | b |\n  | --- | --- |\n", "table", "Apple list repair/end"},
        {"- 项\n\n  | a | b |\n  | --- | --- |\n  ", "- 项\n\n  | a | b |\n  | --- | --- |\n", "table", "Apple list repair/end"},
        {"- 项\n| a | b |\n", "- 项\n| a | b |\n", "text", "lazy list continuation"},
        {"- a\n  - b\n  | x |\n", "- a\n  - b\n  | x |\n", "text", "lazy list continuation"},
        {"> 引用\n| a | b |\n", "> 引用\n| a | b |\n", "text", "quote continuation"},
        {"- 项\n| a | b |\n| --- | --- |\n| 1", "- 项\n| a | b |\n| --- | --- |\n| 1", "text", "Apple lazy repair/end"},
        {"**结果：**\n| a | b |\n| --- | --- |\n| 1 | 2 |\n", "**结果：**\n| a | b |\n| --- | --- |\n| 1 | 2 |\n", "table", "Apple finished table end"},
        {"| a | b |\n| --- | --- |\nfoo", "| a | b |\n| --- | --- |\nfoo", "table", "Apple row without pipes"},
        {"| a | b |\n| --- | --- |\n- 项", "| a | b |\n| --- | --- |\n- 项", "text", "Apple block after table"},
        {"- 项\n\n  | a | b |\n  ", "- 项\n\n  | a | b |\n  | --- | --- |", "table", "Apple indented table end"},
        {"| a | b |\n| --- | --- |\n| 1", "| a | b |\n| --- | --- |\n", "table", "tellsWhereTheTextEnds"},
        {"| a | b |\n| --- | --- |\n| 1 | 2 |\n", "| a | b |\n| --- | --- |\n| 1 | 2 |\n", "table", "tellsWhereTheTextEnds"},
        {"| a | b |\n", "| a | b |\n| --- | --- |", "table", "tellsWhereTheTextEnds"},
        {"| a | b |\n| -", "| a | b |\n| --- | --- |", "table", "tellsWhereTheTextEnds"},
        {"| a | b", "| a | b", "text", "tellsWhereTheTextEnds"},
        {"| a | b |\n| --- | --- |\n\n后文", "| a | b |\n| --- | --- |\n\n后文", "text", "tellsWhereTheTextEnds"},
        {"| a |\n| -\r |\n| x", "| a |\n| -\r |\n| x", "text", "existing JNI CR delimiter"},
        {"| a |\n| -\x0b |\n| x", "| a |\n| -\x0b |\n| x", "text", "existing JNI vertical-tab delimiter"},
        {"| a |\n| -\t |\n| x\n", "| a |\n| -\t |\n| x\n", "table", "existing JNI tab delimiter"},
        {"| a |\n| -\xc2\xa0 |\n| x\n", "| a |\n| -\xc2\xa0 |\n| x\n", "table", "existing JNI NBSP delimiter"},
        {"| a |\n| -\xc2\x85 |\n| x", "| a |\n| -\xc2\x85 |\n| x", "text", "existing JNI NEL delimiter"},
        {"| a |\n| -\xe2\x80\xa8 |\n| x", "| a |\n| -\xe2\x80\xa8 |\n| x", "text", "existing JNI line-separator delimiter"},
        {"| a |\n| -\xe2\x80\xa9 |\n| x", "| a |\n| -\xe2\x80\xa9 |\n| x", "text", "Apple-source paragraph-separator boundary"},
    };
    size_t fence_matched = replay_complete_repairs(fence, sizeof(fence) / sizeof(fence[0]), "fence");
    size_t marker_matched = replay_complete_repairs(marker, sizeof(marker) / sizeof(marker[0]), "marker");
    size_t table_matched = replay_complete_repairs(table, sizeof(table) / sizeof(table[0]), "table");
    if (fence_matched != 22) fail("stream_repair", "manifest", "expected exactly 22 complete fence objects");
    if (marker_matched != 19) fail("stream_repair", "manifest", "expected exactly 19 complete marker objects");
    if (table_matched != 39) fail("stream_repair", "manifest", "expected exactly 39 complete table objects");
    /* Malformed inputs must produce an empty buffer. */
    expect_empty(persona_core_project_stream_repair, "stream_repair", "wrong_schema", "{\"invalid\":true}");
    expect_empty(persona_core_project_stream_repair, "stream_repair", "invalid_json", "not JSON");
    /* A deliberately wrong fence expectation must not compare equal. */
    {
        JValue *input = repair_input("text\n```ts\nconst a");
        JValue *actual = project_case(persona_core_project_stream_repair, input);
        JValue *wrong = repair_expected("text\n```ts\nconst a\n~~~", "text");
        if (jequal(actual, wrong)) fail("stream_repair", "fence_negative", "a wrong fence expectation compared equal");
        jfree(wrong);
        jfree(actual);
        jfree(input);
    }
    printf("c-abi: stream_repair %zu/22 fence + %zu/19 marker/boundary + %zu/39 table/boundary complete objects\n",
           fence_matched, marker_matched, table_matched);
}

/* ---------- plain_open_fence (#9515, #9563) ---------- */

/* The five explicit Apple assertions and 31 source-derived controls are reused verbatim from the independently
 * reviewed #9515 Kotlin corpus. Every input has an independent complete {text} expectation and an explicit drawn
 * array; the core never infers the predicate from the expected output. */
typedef struct {
    const char *input;
    const char *drawn[2];
    size_t drawn_count;
    const char *text;
    const char *source;
} PlainFenceCase;

#define MERMAID_MATH {"mermaid", "math"}, 2
#define NO_DRAWN {NULL, NULL}, 0

static void check_plain_open_fence(void) {
    static const PlainFenceCase cases[] = {
        {"看图：\n```mermaid\ngraph TD", MERMAID_MATH, "看图：\n```\ngraph TD", "Apple explicit"},
        {"  ~~~ math \nx^2\n", MERMAID_MATH, "  ~~~\nx^2\n", "Apple explicit"},
        {"```mermaid\ngraph TD\n```\n", MERMAID_MATH, "```mermaid\ngraph TD\n```\n", "Apple explicit"},
        {"```mermaid\na\n```\n```swift\nlet", MERMAID_MATH, "```mermaid\na\n```\n```swift\nlet", "Apple explicit"},
        {"```swift\nlet", MERMAID_MATH, "```swift\nlet", "Apple explicit"},
        {"", MERMAID_MATH, "", "empty input"},
        {"mermaid", MERMAID_MATH, "mermaid", "no fence run"},
        {"`mermaid`", MERMAID_MATH, "`mermaid`", "inline code span"},
        {"``mermaid\nx", MERMAID_MATH, "``mermaid\nx", "two opener backticks"},
        {"```code```\nx", MERMAID_MATH, "```code```\nx", "extra opener backtick"},
        {"    ```mermaid\nx", MERMAID_MATH, "    ```\nx", "four-column indentation"},
        {"\t~~~math \nx", MERMAID_MATH, "\t~~~\nx", "tab indentation"},
        {"````math \nx", MERMAID_MATH, "````\nx", "four-character opener"},
        {"```mermaid", MERMAID_MATH, "```", "opener only"},
        {"```mermaid\n", MERMAID_MATH, "```\n", "opener and newline"},
        {"```mermaid\r", MERMAID_MATH, "```", "trailing CR"},
        {"```mermaid\r\nx", MERMAID_MATH, "```\nx", "CRLF"},
        {"\r```mermaid\nx", MERMAID_MATH, "\r```\nx", "leading CR"},
        {"```mermaid\xc2\xa0\nx", MERMAID_MATH, "```\nx", "trailing NBSP"},
        {"\xc2\xa0```mermaid\nx", MERMAID_MATH, "\xc2\xa0```mermaid\nx", "leading NBSP"},
        {"```\x0bmermaid\nx", MERMAID_MATH, "```\nx", "vertical tab before info"},
        {"```mermaid\xc2\x85\nx", MERMAID_MATH, "```\nx", "NEL after info"},
        {"```mermaid\xe2\x80\xa8\nx", MERMAID_MATH, "```\nx", "line separator after info"},
        {"```mermaid\xe2\x80\xa9\nx", MERMAID_MATH, "```\nx", "paragraph separator after info"},
        {"```mermaid extra\nx", MERMAID_MATH, "```mermaid extra\nx", "complete predicate"},
        {"```MERMAID\nx", MERMAID_MATH, "```MERMAID\nx", "case-sensitive predicate"},
        {"```mermaid\nx\n~~~\n", MERMAID_MATH, "```\nx\n~~~\n", "different-character closer"},
        {"````mermaid\nx\n```\n", MERMAID_MATH, "````\nx\n```\n", "shorter closer"},
        {"```mermaid\nx\n```\n~~~math\ny", MERMAID_MATH, "```mermaid\nx\n```\n~~~\ny", "open math fence"},
        {"$$\n```mermaid\nx", MERMAID_MATH, "$$\n```mermaid\nx", "fence-looking line inside math"},
        {"```mermaid\n$$\nx", MERMAID_MATH, "```\n$$\nx", "math-looking line inside fence"},
        {"```mermaid\nx", {"math", NULL}, 1, "```mermaid\nx", "wrong drawn predicate"},
        {"```mermaid\nx", NO_DRAWN, "```mermaid\nx", "empty drawn input"},
        {"```mermaid extra\nx", {"mermaid extra", NULL}, 1, "```\nx", "complete drawn info"},
        {"```图 e\xcc\x81 \nx", {"图 e\xcc\x81", NULL}, 1, "```\nx", "decomposed Unicode info"},
    };
    size_t matched = 0;
    for (size_t i = 0; i < sizeof(cases) / sizeof(cases[0]); i++) {
        const PlainFenceCase *c = &cases[i];
        JValue *input = repair_input(c->input);
        JValue *drawn = jnew(J_ARRAY);
        for (size_t j = 0; j < c->drawn_count; j++) {
            if (!drawn) fail("plain_open_fence", c->source, "invalid drawn array");
            jpush(drawn, jstring(c->drawn[j]));
        }
        jset(input, "drawn", drawn);
        JValue *actual = project_case(persona_core_project_plain_open_fence, input);
        JValue *expected = jnew(J_OBJECT);
        jset(expected, "text", jstring(c->text));
        if (!input || !expected || jcount(expected) != 1 || !actual) {
            fail("plain_open_fence", c->source, "empty projection or incomplete expected object");
        } else if (!jequal(actual, expected)) {
            fail("plain_open_fence", c->source, "complete {text} object differs");
        } else {
            matched++;
        }
        jfree(expected);
        jfree(actual);
        jfree(input);
    }
    if (matched != 35) fail("plain_open_fence", "manifest", "expected exactly 35 complete positive objects");
    expect_empty(persona_core_project_plain_open_fence, "plain_open_fence", "missing_drawn", "{\"text\":\"```mermaid\"}");
    expect_empty(persona_core_project_plain_open_fence, "plain_open_fence", "missing_text", "{\"drawn\":[]}");
    expect_empty(persona_core_project_plain_open_fence, "plain_open_fence", "wrong_text_type", "{\"text\":1,\"drawn\":[]}");
    expect_empty(persona_core_project_plain_open_fence, "plain_open_fence", "wrong_drawn_type", "{\"text\":\"x\",\"drawn\":1}");
    expect_empty(persona_core_project_plain_open_fence, "plain_open_fence", "wrong_drawn_item", "{\"text\":\"x\",\"drawn\":[1]}");
    expect_empty(persona_core_project_plain_open_fence, "plain_open_fence", "invalid_json", "not JSON");
    {
        JValue *input = repair_input("看图：\n```mermaid\ngraph TD");
        JValue *drawn = jnew(J_ARRAY);
        jpush(drawn, jstring("mermaid"));
        jset(input, "drawn", drawn);
        JValue *actual = project_case(persona_core_project_plain_open_fence, input);
        JValue *wrong = jnew(J_OBJECT);
        jset(wrong, "text", jstring("看图：\n```mermaid\ngraph TD"));
        if (jequal(actual, wrong)) fail("plain_open_fence", "wrong_complete_expectation", "a wrong expectation compared equal");
        jfree(wrong);
        jfree(actual);
        jfree(input);
    }
    printf("c-abi: plain_open_fence %zu/35 complete {text} objects; malformed inputs and wrong expectations rejected\n", matched);
}

static void check_plain_open_fence_wrong_predicate(void) {
    JValue *input = repair_input("```swift\nx");
    JValue *drawn = jnew(J_ARRAY);
    jpush(drawn, jstring("mermaid"));
    jpush(drawn, jstring("math"));
    jset(input, "drawn", drawn);
    JValue *actual = project_case(persona_core_project_plain_open_fence, input);
    JValue *wrong = jnew(J_OBJECT);
    jset(wrong, "text", jstring("```\nx"));
    if (jequal(actual, wrong)) fail("plain_open_fence", "wrong_non_drawn_expectation", "a wrong expectation compared equal");
    jfree(wrong);
    jfree(actual);
    jfree(input);
}

/* ---------- answer + display_answer ---------- */
static const char *const question_manifest[] = {
    "all_answered_can_submit_from_earlier_page", "blank_other_cannot_submit", "blank_other_uses_picks",
    "empty_answer_cannot_submit", "last_page_missing_answer_returns_to_gap", "multiple_other_overrides_picks",
    "multiple_pick_toggles_off", "multiple_pick_waits_for_submit", "multiple_picks_follow_option_order",
    "multiple_questions_send_original_keys", "next_page_does_not_send", "other_answer_trimmed",
    "sending_disables_option", "single_pick_clears_other", "single_tap_sends_original_label",
};

static const char *const recommended_manifest[] = {
    "recommended_case_sensitive", "recommended_chinese_ascii", "recommended_chinese_fullwidth",
    "recommended_corefoundation_boundary",
    "recommended_suffix_only", "recommended_spaced", "recommended_trailing_space",
    "recommended_trims_prefix_space", "recommended_unspaced",
};

/* Builds the fixture's conditional expected shape from the full transition, mirroring the Kotlin replay. */
static JValue *answer_expected_shape(const JValue *c, const JValue *transition, int recommended) {
    const JValue *input = jget(c, "input");
    const JValue *operation = jget(input, "operation");
    const JValue *interaction = jget(input, "interaction");
    if (!operation || !interaction) return NULL;
    long page = 0, actual_page = 0;
    if (!jint(jget(operation, "page"), &page) || page < 0 || !jint(jget(transition, "page"), &actual_page)) return NULL;
    JValue *shape = jnew(J_OBJECT);
    if (!shape) return NULL;
    jset(shape, "allowed", jclone(jget(transition, "allowed")));
    jset(shape, "resolution", jclone(jget(transition, "resolution")));
    if (actual_page != page) jset(shape, "next_page", jclone(jget(transition, "page")));
    const JValue *question = jat(jget(jget(input, "interaction"), "questions"), (size_t)page);
    int multi = 0;
    jbool(jget(question, "multi_select"), &multi);
    int allowed = 0;
    jbool(jget(transition, "allowed"), &allowed);
    const char *action = jstr(jget(operation, "action"));
    if (action && strcmp(action, "pick_option") == 0 && allowed && multi) {
        jset(shape, "picks", jclone(jget(transition, "picks")));
    }
    if (recommended) {
        long option_index = -1;
        if (!jint(jget(operation, "option_index"), &option_index)) { jfree(shape); return NULL; }
        const JValue *option = jat(jget(question, "options"), (size_t)option_index);
        const char *label = jstr(jget(option, "label"));
        if (!label) { jfree(shape); return NULL; }
        /* display_answer takes a bare JSON string, not an object. */
        Buffer encoded = {0};
        write_json_string(&encoded, label, strlen(label));
        PersonaCoreBytes result = persona_core_display_answer((const uint8_t *)encoded.data, encoded.length);
        buf_free(&encoded);
        JValue *display = NULL;
        if (result.data && result.length) display = json_parse(result.data, result.length);
        persona_core_bytes_free(result);
        if (!display) { jfree(shape); return NULL; }
        jset(shape, "display", display);
    }
    return shape;
}

static void check_answer_file(const char *fixtures, const char *file, int recommended, size_t expected_count) {
    char path[4096];
    snprintf(path, sizeof(path), "%s/answer/%s", fixtures, file);
    JValue *doc = load_json(path);
    if (!doc) { fail("answer", file, "cannot load fixture"); return; }
    JValue *cases = jget(doc, "cases");
    if (jcount(cases) != expected_count) fail("answer", file, "unexpected case count");
    size_t replayed = 0;
    const JValue *first = NULL;
    for (size_t i = 0; i < jcount(cases); i++) {
        const JValue *c = jat(cases, i);
        const char *name = jstr(jget(c, "name"));
        if (!name) continue;
        if (!manifest_has(recommended ? recommended_manifest : question_manifest, expected_count, name)) {
            fail("answer", name, "case is not in the exact manifest");
            continue;
        }
        if (strcmp(name, "single_tap_sends_original_label") == 0) first = c;
        JValue *transition = project_case(persona_core_project_answer, jget(c, "input"));
        if (!transition) { fail("answer", name, "empty transition"); continue; }
        JValue *shape = answer_expected_shape(c, transition, recommended);
        if (!shape) { fail("answer", name, "cannot build the expected shape"); jfree(transition); continue; }
        if (!jequal(shape, jget(c, "expected"))) {
            fail("answer", name, "complete expected object differs from the unchanged fixture");
        } else {
            replayed++;
        }
        jfree(shape);
        jfree(transition);
    }
    if (replayed != expected_count) fail("answer", file, "not every case matched");
    printf("c-abi: answer %s %zu/%zu complete expected objects\n", file, replayed, expected_count);

    if (!recommended && first) {
        /* Invalid page and out-of-range option must return an empty buffer, not a transition. */
        for (int variant = 0; variant < 2; variant++) {
            JValue *input = jclone(jget(first, "input"));
            JValue *operation = jget(input, "operation");
            JValue *number = jnew(J_NUMBER);
            const char *literal = "99";
            number->u.number.text = jstrdup(literal);
            number->u.number.length = 2;
            jset(operation, variant == 0 ? "page" : "option_index", number);
            Buffer encoded = {0};
            write_canonical(&encoded, input);
            PersonaCoreBytes result = persona_core_project_answer((const uint8_t *)encoded.data, encoded.length);
            if (result.data || result.length) fail("answer", variant == 0 ? "invalid_page" : "invalid_option", "did not return an empty buffer");
            persona_core_bytes_free(result);
            buf_free(&encoded);
            jfree(input);
        }
        /* A deliberately wrong expectation must be detected by the complete-object comparison. */
        JValue *transition = project_case(persona_core_project_answer, jget(first, "input"));
        JValue *shape = answer_expected_shape(first, transition, 0);
        JValue *wrong = jnew(J_OBJECT);
        jset(wrong, "allowed", jbool_value(0));
        jset(wrong, "resolution", jnew(J_NULL));
        if (shape && jequal(shape, wrong)) fail("answer", "wrong_expectation", "a wrong expected object compared equal");
        jfree(wrong);
        jfree(shape);
        jfree(transition);
    }
    jfree(doc);
}

static void check_answer_boundaries(void) {
    /* U+200B is not Apple whitespace: a zero-width-space answer stays non-blank where the fixtures say so, and the
     * display trim keeps the trailing newline. Both expectations are asserted literally, not derived from the core. */
    const char *submit = "{\"interaction\":{\"kind\":\"question\",\"questions\":[{\"question\":\"One\","
                         "\"options\":[{\"label\":\"Yes\"}]}]},\"operation\":{\"action\":\"submit\",\"page\":0,"
                         "\"picks\":{},\"other\":{\"One\":\" \xe2\x80\x8b \"}}}";
    PersonaCoreBytes result = persona_core_project_answer((const uint8_t *)submit, strlen(submit));
    JValue *transition = result.data && result.length ? json_parse(result.data, result.length) : NULL;
    persona_core_bytes_free(result);
    if (!transition) { fail("answer", "u200b", "no transition"); return; }
    int allowed = 1;
    jbool(jget(transition, "allowed"), &allowed);
    if (allowed) fail("answer", "u200b", "a zero-width-space-only other answer must not submit");
    jfree(transition);

    const char *label = "\"\xe2\x80\x8b A\\n (Recommended)\"";
    result = persona_core_display_answer((const uint8_t *)label, strlen(label));
    JValue *display = result.data && result.length ? json_parse(result.data, result.length) : NULL;
    persona_core_bytes_free(result);
    JValue *expected = jnew(J_OBJECT);
    jset(expected, "text", jstring("A\n"));
    jset(expected, "recommended", jbool_value(1));
    if (!display || !jequal(display, expected)) fail("answer", "display_u200b", "display trim/recommendation boundary differs");
    jfree(display);
    jfree(expected);
    expect_empty(persona_core_project_answer, "answer", "wrong_schema", "{\"invalid\":true}");
    expect_empty(persona_core_project_answer, "answer", "invalid_json", "not JSON");
    expect_empty(persona_core_display_answer, "answer", "display_not_a_string", "{\"label\":1}");
}

/* ---------- turns (static cases + the checked-in current-iOS overlay) ---------- */

static int wake_pending(const JValue *wake, const char *name, const char *turn_id) {
    const JValue *pending = jget(wake, "pending");
    for (size_t i = 0; i < jcount(pending); i++) {
        const JValue *reference = jat(pending, i);
        const char *c = jstr(jget(reference, "case"));
        const char *t = jstr(jget(reference, "turn"));
        if (c && t && strcmp(c, name) == 0 && strcmp(t, turn_id) == 0) return 1;
    }
    return 0;
}

/* Applies the overlay exactly as the Kotlin replay does: drop the stale wake key, set has_pending_wake per the
 * overlay's pending references, then apply each case entry's `replace` and `turn_fields`. */
static JValue *expected_turns(const JValue *c, const JValue *overlay, int apply_case_patch, int *ok) {
    const char *name = jstr(jget(c, "name"));
    const JValue *wake = jget(overlay, "turn_wake_state");
    const char *drop = jstr(jget(wake, "drop"));
    const char *set = jstr(jget(wake, "set"));
    *ok = 0;
    JValue *expected = jclone(jget(c, "expected"));
    if (!expected || !drop || !set) { jfree(expected); return NULL; }
    JValue *turns = jget(expected, "turns");
    for (size_t i = 0; i < jcount(turns); i++) {
        JValue *turn = turns->u.array.items[i];
        const char *id = jstr(jget(turn, "id"));
        int found = 0;
        for (size_t m = 0; m < turn->u.object.count; m++) {
            if (strcmp(turn->u.object.members[m].key, drop) == 0) {
                free(turn->u.object.members[m].key);
                jfree(turn->u.object.members[m].value);
                memmove(&turn->u.object.members[m], &turn->u.object.members[m + 1],
                        (turn->u.object.count - m - 1) * sizeof(JMember));
                turn->u.object.count--;
                found = 1;
                break;
            }
        }
        if (!found || !id) { fail("turns", name ? name : "?", "stale wake drop key missing"); jfree(expected); return NULL; }
        if (jget(turn, set)) { fail("turns", name, "turn already carries the wake set key"); jfree(expected); return NULL; }
        jset(turn, set, jbool_value(wake_pending(wake, name, id)));
    }
    if (apply_case_patch) {
        const JValue *entries = jget(overlay, "cases");
        for (size_t i = 0; i < jcount(entries); i++) {
            const JValue *entry = jat(entries, i);
            const char *entry_name = jstr(jget(entry, "name"));
            if (!entry_name || strcmp(entry_name, name) != 0) continue;
            const JValue *replace = jget(entry, "replace");
            for (size_t m = 0; m < jcount(replace); m++) {
                jset(expected, replace->u.object.members[m].key, jclone(replace->u.object.members[m].value));
            }
            /* `replace` may have replaced the whole turns array; re-read it before applying turn fields. */
            turns = jget(expected, "turns");
            const JValue *fields = jget(entry, "turn_fields");
            for (size_t m = 0; m < jcount(fields); m++) {
                const char *id = fields->u.object.members[m].key;
                const JValue *patch = fields->u.object.members[m].value;
                size_t matched = 0;
                for (size_t t = 0; t < jcount(turns); t++) {
                    JValue *turn = turns->u.array.items[t];
                    const char *turn_id = jstr(jget(turn, "id"));
                    if (turn_id && strcmp(turn_id, id) == 0) {
                        matched++;
                        for (size_t f = 0; f < jcount(patch); f++) {
                            jset(turn, patch->u.object.members[f].key, jclone(patch->u.object.members[f].value));
                        }
                    }
                }
                if (matched != 1) { fail("turns", name, "overlay must name exactly one turn"); jfree(expected); return NULL; }
            }
        }
    }
    *ok = 1;
    JValue *result = jclone(turns);
    jfree(expected);
    return result;
}

/* The exact 57 static cases, the same manifest the Kotlin replay asserts. The four operation-sequence cases are the
 * only corpus members excluded here; three of the 57 compare empty turn arrays and are not turn-object coverage. */
static const char *const turns_manifest[] = {
    "absorbed_user_images", "background_running_badge", "closed_work_identity",
    "compaction_stays_inside_work", "empty_session", "empty_thinking_between_tools_is_retained",
    "failed_tool_counts_known_failure", "fold_counts_tools_and_thoughts", "frozen_snapshot_excludes_newer_items",
    "frozen_uses_numeric_block_order", "interrupt_is_trailing_notice", "last_result_for_call_wins",
    "late_result_attaches_to_original_call", "live_answer_after_wake", "live_empty_work",
    "live_queued_message_keeps_position", "live_reply_stays_after_work", "live_tail_runs_behind_chip",
    "long_answer_after_wake", "menu_owner_per_message", "missing_start_time_hides_duration",
    "missing_start_time_uses_first_step", "missing_tool_result_is_running", "monitor_event_uses_first_detail_line",
    "multiple_interactions_in_footer", "multiple_wakes_pick_latest_answer", "notification_without_wake",
    "older_page_stays_visible_during_freeze", "only_last_reply_in_each_wake_is_candidate", "open_queued_messages_work",
    "open_work_identity", "orphan_assistant", "orphan_tool_result_is_not_a_row",
    "orphan_wake_opens_with_notice", "ordinary_user_starts_next_turn", "photos_after_wake_stay_with_message",
    "plain_exchange", "queued_without_existing_turn", "recap_separates_turns",
    "regular_user_images", "short_reply_after_wake_is_the_answer", "single_interaction_in_footer",
    "standalone_empty_thinking_hidden", "task_notices_find_calls", "task_status_outcomes",
    "task_title_containing_interrupt_is_not_interrupt", "task_without_loaded_call_uses_title", "thinking_before_between_after_tools",
    "thinking_narration_preserved", "three_users_apart_without_steps", "timed_work_ends_at_answer",
    "tool_images_belong_to_call", "trailing_tool_after_answer", "unknown_item_is_ignored",
    "wake_after_recap_reopens_turn", "wake_without_any_reply", "finished_queued_messages_apart",
};

static int turn_empty_only(const char *name) {
    return strcmp(name, "empty_session") == 0 || strcmp(name, "single_interaction_in_footer") == 0
        || strcmp(name, "multiple_interactions_in_footer") == 0;
}

static void check_turns(const char *fixtures) {
    char path[4096];
    snprintf(path, sizeof(path), "%s/lines/ios/differences.json", fixtures);
    JValue *overlay = load_json(path);
    if (!overlay) { fail("turns", "overlay", "the checked-in current-iOS overlay is required"); return; }
    static const char *const files[] = {
        "folds.json", "frozen.json", "layout.json", "queued.json", "rebuild.json",
        "structure.json", "tasks.json", "wakes.json", "work.json",
    };
    size_t replayed = 0, turn_objects = 0, corpus = 0;
    JValue *plain_input = NULL; /* cloned: the fixture documents are freed after each file */
    for (size_t f = 0; f < sizeof(files) / sizeof(files[0]); f++) {
        snprintf(path, sizeof(path), "%s/lines/%s", fixtures, files[f]);
        JValue *doc = load_json(path);
        if (!doc) { fail("turns", files[f], "cannot load fixture"); continue; }
        JValue *cases = jget(doc, "cases");
        for (size_t i = 0; i < jcount(cases); i++) {
            const JValue *c = jat(cases, i);
            const char *name = jstr(jget(c, "name"));
            if (!name) continue;
            corpus++;
            const JValue *expected = jget(c, "expected");
            const JValue *input = jget(c, "input");
            if (jget(expected, "checkpoints") || jget(input, "operations")) continue; /* operation cases */
            if (!input) { fail("turns", name, "case has no input object"); continue; }
            if (!manifest_has(turns_manifest, 57, name)) {
                fail("turns", name, "static case is not in the exact 57-case manifest");
                continue;
            }
            if (strcmp(name, "plain_exchange") == 0) {
                jfree(plain_input);
                plain_input = jclone(input);
            }
            JValue *actual = project_case(persona_core_project_turns, jget(c, "input"));
            if (!actual) { fail("turns", name, "empty projection"); continue; }
            int ok = 0;
            JValue *wanted = expected_turns(c, overlay, 1, &ok);
            if (!ok) { jfree(actual); continue; }
            if (!jequal(actual, wanted)) {
                fail("turns", name, "complete turns array differs from the fixture plus the current-iOS overlay");
            } else {
                replayed++;
                if (turn_empty_only(name)) {
                    if (jcount(wanted) != 0) fail("turns", name, "an empty-array case gained turns; it is not layout coverage");
                } else {
                    if (jcount(wanted) == 0) fail("turns", name, "a non-empty case has no turn-grouping coverage");
                    turn_objects += jcount(wanted);
                }
            }
            jfree(wanted);
            jfree(actual);
        }
        jfree(doc);
    }
    if (corpus != 61) fail("turns", "manifest", "the corpus must hold exactly 61 cases including the four operation ones");
    if (replayed != 57) fail("turns", "manifest", "exactly 57 static cases must replay");
    if (turn_objects != 73) fail("turns", "manifest", "the 54 non-empty cases must hold 73 complete turn objects");
    printf("c-abi: turns %zu/57 static cases, %zu complete turn objects, overlay applied client-side\n", replayed, turn_objects);

    if (plain_input) {
        JValue *actual = project_case(persona_core_project_turns, plain_input);
        JValue *wrong = jnew(J_ARRAY);
        if (actual && jequal(actual, wrong)) fail("turns", "wrong_expectation", "a wrong expected array compared equal");
        jfree(wrong);
        jfree(actual);
    }
    jfree(plain_input);
    expect_empty(persona_core_project_turns, "turns", "wrong_schema", "{\"invalid\":true}");
    expect_empty(persona_core_project_turns, "turns", "invalid_json", "not JSON");
    jfree(overlay);
}

/* ---------- task_index ---------- */

static const char *const task_index_manifest[] = {
    "task_notices_find_calls", "task_title_containing_interrupt_is_not_interrupt",
    "monitor_event_uses_first_detail_line", "task_without_loaded_call_uses_title", "task_status_outcomes",
};

static void check_task_index(const char *fixtures) {
    static const char *const files[] = {
        "folds.json", "frozen.json", "layout.json", "queued.json", "rebuild.json",
        "structure.json", "tasks.json", "wakes.json", "work.json",
    };
    char path[4096];
    size_t replayed = 0;
    int receipt_checked = 0;
    JValue *first_input = NULL; /* cloned: the fixture documents are freed after each file */
    for (size_t f = 0; f < sizeof(files) / sizeof(files[0]); f++) {
        snprintf(path, sizeof(path), "%s/lines/%s", fixtures, files[f]);
        JValue *doc = load_json(path);
        if (!doc) { fail("task_index", files[f], "cannot load fixture"); continue; }
        JValue *cases = jget(doc, "cases");
        for (size_t i = 0; i < jcount(cases); i++) {
            const JValue *c = jat(cases, i);
            const char *name = jstr(jget(c, "name"));
            if (!name) continue;
            const JValue *expected = jget(jget(c, "expected"), "task_index");
            int receipt = strcmp(name, "background_running_badge") == 0;
            if (!expected && !receipt) continue;
            if (jget(jget(c, "input"), "operations")) continue;
            if (!receipt && !manifest_has(task_index_manifest, 5, name)) {
                fail("task_index", name, "case is not in the exact five-case manifest");
                continue;
            }
            if (strcmp(name, "task_notices_find_calls") == 0) {
                jfree(first_input);
                first_input = jclone(jget(c, "input"));
            }
            JValue *actual = project_case(persona_core_project_task_index, jget(c, "input"));
            if (!actual) { fail("task_index", name, "empty projection"); continue; }
            if (receipt) {
                /* A background receipt starts its call with no notices, no statuses and no timestamps, and retains
                 * the original tool description. */
                const JValue *started = jget(actual, "started");
                const char *only = jstr(jat(started, 0));
                if (jcount(started) != 1 || !only || strcmp(only, "call_a") != 0
                    || jcount(jget(actual, "calls")) != 0 || jcount(jget(actual, "statuses")) != 0
                    || jcount(jget(actual, "started_at")) != 0 || jcount(jget(actual, "descriptions")) != 1) {
                    fail("task_index", name, "background receipt boundary differs");
                } else {
                    receipt_checked = 1;
                }
            } else if (!jequal(actual, expected)) {
                fail("task_index", name, "complete expected object differs from the unchanged fixture");
            } else {
                replayed++;
            }
            jfree(actual);
        }
        jfree(doc);
    }
    if (replayed != 5) fail("task_index", "manifest", "exactly five complete expected objects must replay");
    if (!receipt_checked) fail("task_index", "background_running_badge", "background receipt case not replayed");
    printf("c-abi: task_index %zu/5 complete expected objects plus the background receipt\n", replayed);

    if (first_input) {
        JValue *actual = project_case(persona_core_project_task_index, first_input);
        JValue *wrong = jnew(J_OBJECT);
        jset(wrong, "started", jnew(J_ARRAY));
        jset(wrong, "calls", jnew(J_OBJECT));
        jset(wrong, "descriptions", jnew(J_OBJECT));
        jset(wrong, "started_at", jnew(J_OBJECT));
        jset(wrong, "statuses", jnew(J_OBJECT));
        if (actual && jequal(actual, wrong)) fail("task_index", "wrong_expectation", "a wrong expected object compared equal");
        jfree(wrong);
        jfree(actual);
    }
    jfree(first_input);
    expect_empty(persona_core_project_task_index, "task_index", "wrong_schema", "{\"invalid\":true}");
    expect_empty(persona_core_project_task_index, "task_index", "invalid_json", "not JSON");
}

/* ---------- production WebSocket Envelope scalars (#8995) ---------- */

static void check_transport_envelope(const char *fixtures) {
    char path[4096];
    snprintf(path, sizeof(path), "%s/wire-envelope/frames.json", fixtures);
    JValue *doc = load_json(path);
    const JValue *cases = jget(doc, "cases");
    if (!cases) fail("transport", "manifest", "missing #8955 fixture");
    static const char *const expected[][3] = {
        {"items_wrong_other_event_key_drops_event", "wrong_type", "rows"},
        {"hello_wrong_features_type_drops_event", "wrong_type", "features"},
        {"hello_rows_must_be_integer", "wrong_type", "rows"},
        {"hello_non_object_is_not_an_event", "not_object", ""},
        {"unknown_type_still_checks_known_keys", "wrong_type", "features"},
        {"missing_type_is_dropped", "missing_key", "type"},
        {"null_type_is_dropped", "missing_key", "type"},
        {"numeric_type_is_dropped", "wrong_type", "type"},
        {"items_missing_machine_id_drops_event", "missing_key", "machine_id"},
        {"items_missing_session_id_drops_event", "missing_key", "session_id"},
        {"items_from_seq_must_be_integer", "wrong_type", "from_seq"},
        {"items_backlog_must_be_boolean", "wrong_type", "backlog"},
        {"mesh_wrong_outer_key_type_drops_event", "wrong_type", "build"},
        {"inbox_wrong_items_type_drops_event", "wrong_type", "items"},
        {"unknown_type_wrong_backlog_drops_event", "wrong_type", "backlog"},
        {"hello_wrong_from_seq_drops_event", "wrong_type", "from_seq"},
        {"hello_wrong_build_type_drops_event", "wrong_type", "build"},
        {"inbox_shared_scalars_check_even_when_unused", "wrong_type", "machine_id"},
        {"items_data_must_be_string_or_null", "wrong_type", "data"},
        {"screen_numeric_status_drops_event", "wrong_type", "status"},
    };
    size_t replayed = 0;
    for (size_t i = 0; i < jcount(cases); i++) {
        const JValue *c = jat(cases, i);
        const char *name = jstr(jget(c, "name"));
        const char *outcome = jstr(jget(jget(c, "expected"), "outcome"));
        if (!name || !outcome || strcmp(outcome, "dropped") != 0) continue;
        // Only the shared scalar cases belong to #8995. Full Item / Fleet / other event routing is out of scope.
        if (strncmp(name, "items_missing_", 15) == 0 || strncmp(name, "inbox_fleet_", 12) == 0 ||
            strcmp(name, "items_invalid_item_scalar_drops_event") == 0 ||
            strcmp(name, "items_unprojected_number_never_panics") == 0 ||
            strcmp(name, "fleet_requires_fleet_payload") == 0 ||
            strcmp(name, "screen_missing_session_id_drops_event") == 0 ||
            strcmp(name, "sessions_list_requires_revision") == 0) continue;
        const JValue *expected_case = NULL;
        for (size_t j = 0; j < sizeof(expected) / sizeof(expected[0]); j++) {
            if (strcmp(name, expected[j][0]) == 0) { expected_case = c; break; }
        }
        if (!expected_case) {
            char message[256];
            snprintf(message, sizeof(message), "new shared-scalar dropped case is not placed: %s", name);
            fail("transport", name, message);
            continue;
        }
        JValue *actual = project_case(persona_core_transport_frame, jget(c, "input"));
        const JValue *error = jget(actual, "error");
        if (!error) { fail("transport", name, "wrong-known-key frame was not refused"); jfree(actual); continue; }
        const char *code = jstr(jget(error, "code"));
        const char *detail = jstr(jget(error, "detail"));
        const char *expected_key = jstr(jget(jget(c, "expected"), "key"));
        size_t j = 0;
        while (j < sizeof(expected) / sizeof(expected[0]) && strcmp(name, expected[j][0]) != 0) j++;
        if (!code || !detail || strcmp(code, expected[j][1]) != 0 ||
            (expected_key ? strcmp(detail, expected_key) != 0 : detail[0] != 0))
            fail("transport", name, "refusal code/key differs from the source-derived fixture");
        jfree(actual);
        replayed++;
    }
    if (replayed != sizeof(expected) / sizeof(expected[0]))
        fail("transport", "manifest", "every named shared-scalar case must replay");
    const char *mixed = "{\"type\":\"hello\",\"items\":[],\"rows\":\"bad\",\"history\":\"\\ud83d\"}";
    PersonaCoreBytes mixed_result = persona_core_transport_frame((const uint8_t *)mixed, strlen(mixed));
    JValue *mixed_decoded = mixed_result.data && mixed_result.length ? json_parse(mixed_result.data, mixed_result.length) : NULL;
    // Source-undetermined: the mixed rows/history input must be refused, never silently Other. Exact Foundation
    // error priority is not asserted here; rows in isolation below has an unambiguous wrong_type expectation.
    const char *mixed_code = jstr(jget(jget(mixed_decoded, "error"), "code"));
    if (!mixed_code) fail("transport", "nested_malformed_scalar", "valid items must not hide another bad scalar");
    jfree(mixed_decoded);
    persona_core_bytes_free(mixed_result);
    const char *rows = "{\"type\":\"hello\",\"items\":[],\"rows\":\"bad\"}";
    PersonaCoreBytes rows_result = persona_core_transport_frame((const uint8_t *)rows, strlen(rows));
    JValue *rows_decoded = rows_result.data && rows_result.length ? json_parse(rows_result.data, rows_result.length) : NULL;
    const char *rows_code = jstr(jget(jget(rows_decoded, "error"), "code"));
    const char *rows_detail = jstr(jget(jget(rows_decoded, "error"), "detail"));
    if (!rows_code || strcmp(rows_code, "wrong_type") != 0 || !rows_detail || strcmp(rows_detail, "rows") != 0)
        fail("transport", "rows_type", "rows is Int? in LiveConnection.swift's Envelope");
    jfree(rows_decoded);
    persona_core_bytes_free(rows_result);
    const char *other = "{\"type\":\"future_event\",\"unknown\":1.5}";
    PersonaCoreBytes result = persona_core_transport_frame((const uint8_t *)other, strlen(other));
    JValue *decoded = result.data && result.length ? json_parse(result.data, result.length) : NULL;
    const char *frame = jstr(jget(decoded, "frame"));
    if (!frame || strcmp(frame, "other") != 0) fail("transport", "unknown_event", "unknown type must remain Other");
    jfree(decoded);
    persona_core_bytes_free(result);
    jfree(doc);
    printf("c-abi: transport %zu shared-scalar refusals plus Other routing\n", replayed);
}

/* ---------- viewed images: real C ABI plus complete ordinary/folded expected objects ---------- */

static JValue *named_case(const JValue *doc, const char *name) {
    JValue *cases = jget(doc, "cases");
    for (size_t i = 0; i < jcount(cases); i++) {
        JValue *c = jat(cases, i);
        const char *candidate = jstr(jget(c, "name"));
        if (candidate && strcmp(candidate, name) == 0) return c;
    }
    return NULL;
}

static JValue *fold_image(const char *item_id, const char *tool_use_id, const char *tool, const char *source,
                          const char *path, long size, long width, long height) {
    JValue *image = jnew(J_OBJECT);
    if (item_id) jset(image, "item_id", jstring(item_id));
    jset(image, "tool_use_id", jstring(tool_use_id));
    jset(image, "tool", jstring(tool));
    jset(image, "source", jstring(source));
    if (path) jset(image, "path", jstring(path));
    jset(image, "mime", jstring("image/png"));
    if (size > 0) jset(image, "size", jnumber(size));
    if (width > 0) jset(image, "width", jnumber(width));
    if (height > 0) jset(image, "height", jnumber(height));
    return image;
}

static JValue *expected_viewed(const char *id, const char *const *ids, size_t count) {
    JValue *expected = jnew(J_OBJECT);
    jset(expected, "id", jstring(id));
    JValue *images = jnew(J_ARRAY);
    for (size_t i = 0; i < count; i++) jpush(images, jstring(ids[i]));
    jset(expected, "image_ids", images);
    jset(expected, "is_input", jbool_value(0));
    jset(expected, "type", jstring("viewed"));
    return expected;
}

static void check_viewed_images(const char *fixtures) {
    char path[4096];
    snprintf(path, sizeof(path), "%s/lines/work.json", fixtures);
    JValue *work = load_json(path);
    JValue *tool = named_case(work, "tool_images_belong_to_call");
    snprintf(path, sizeof(path), "%s/lines/ios/differences.json", fixtures);
    JValue *overlay = load_json(path);
    JValue *entry = named_case(overlay, "tool_images_belong_to_call");
    const JValue *expected = NULL;
    JValue *lines = jget(jget(entry, "replace"), "lines");
    for (size_t i = 0; i < jcount(lines); i++) {
        JValue *line = jat(lines, i);
        const char *type = jstr(jget(line, "type"));
        if (type && strcmp(type, "viewed") == 0) expected = line;
    }
    if (!tool || !expected) fail("viewed_images", "ordinary", "missing source input or complete post-overlay expected");
    JValue *actual = project_case(persona_core_project_viewed_images, jget(tool, "input"));
    if (!actual || !jequal(actual, expected)) {
        fail("viewed_images", "tool_images_belong_to_call", "complete post-overlay viewed object differs");
    }
    if (actual && jequal(actual, jget(jget(tool, "expected"), "lines"))) {
        fail("viewed_images", "overlay_shape", "compared a line with the whole lines array");
    }
    JValue *wrong = jclone(expected);
    jset(wrong, "id", jstring("vi-fold:2#0"));
    if (actual && jequal(actual, wrong)) fail("viewed_images", "wrong_expectation", "wrong owner compared equal");
    jfree(wrong);
    jfree(actual);

    snprintf(path, sizeof(path), "%s/lines/folds.json", fixtures);
    JValue *folds = load_json(path);
    JValue *fold_case = named_case(folds, "fold_counts_tools_and_thoughts");
    JValue *input = jclone(jget(fold_case, "input"));
    JValue *items = jget(input, "items");
    JValue *fold = NULL;
    for (size_t i = 0; i < jcount(items); i++) {
        JValue *item = jat(items, i);
        const char *kind = jstr(jget(item, "kind"));
        if (kind && strcmp(kind, "fold") == 0) fold = jget(item, "fold");
    }
    if (!fold) fail("viewed_images", "fold_input", "source fold not found");
    JValue *images = jnew(J_ARRAY);
    /* ViewedImagesTests.aFoldGivesTheSameStripAsItsWork is the independent source for these four FoldImage values. */
    jpush(images, fold_image("5#0", "a", "Read", "read", "/w/shot.png", 100, 4, 3));
    jpush(images, fold_image("8#0", "b", "mcp__persona__computer_state", "screenshot", NULL, 900, 16, 10));
    jpush(images, fold_image(NULL, "d", "Read", "read", "/w/big.JPG", 0, 0, 0));
    jpush(images, fold_image("20#0", "g", "mcp__persona__browser_look", "browser", NULL, 300, 8, 5));
    jset(fold, "images", images);
    JValue *fold_actual = project_case(persona_core_project_viewed_images, input);
    static const char *const ids[] = {
        "p:/w/shot.png", "s:image/png:900:16x10", "p:/w/big.JPG", "s:image/png:300:8x5",
    };
    JValue *fold_expected = expected_viewed("vi-1#0", ids, 4);
    if (!fold_actual || !jequal(fold_actual, fold_expected)) {
        fail("viewed_images", "folded_work", "complete source-derived folded viewed object differs");
    }
    JValue *wrong_fold = expected_viewed("vi-1#0", ids, 3);
    if (fold_actual && jequal(fold_actual, wrong_fold)) {
        fail("viewed_images", "fold_wrong_expectation", "incomplete expected compared equal");
    }
    jfree(wrong_fold);
    jfree(fold_expected);
    jfree(fold_actual);
    jfree(input);
    JValue *empty_fold_input = jclone(jget(fold_case, "input"));
    jfree(folds);

    expect_empty(persona_core_project_viewed_images, "viewed_images", "wrong_schema", "{\"invalid\":true}");
    expect_empty(persona_core_project_viewed_images, "viewed_images", "invalid_json", "not JSON");
    expect_empty(persona_core_project_viewed_images, "viewed_images", "no_work", "{\"items\":[]}");
    JValue *empty_fold_actual = project_case(persona_core_project_viewed_images, empty_fold_input);
    if (empty_fold_actual) fail("viewed_images", "no_fold_images", "fold without images returned a viewed line");
    jfree(empty_fold_actual);
    jfree(empty_fold_input);
    jfree(overlay);
    jfree(work);
    puts("c-abi: viewed_images ordinary post-overlay and folded complete expected objects; negatives rejected");
}

/* ---------- Agents Needs You: exact ordered manifest and complete results ---------- */

static void check_needs_you(const char *fixtures) {
    static const char *const names[] = {
        "cards_of_one_session_are_one_row",
        "a_session_waiting_in_its_terminal_is_a_row",
        "rows_go_oldest_first",
        "a_card_with_no_session_is_its_own_row",
        "a_card_makes_its_session_wait_whatever_its_state",
        "persona_conversations_are_not_agents",
        "muted_and_quiet_agents_are_rows_but_not_on_the_badge",
        "other_states_do_not_need_the_user",
        "a_childs_card_counts_under_its_parent",
        "a_side_counts_under_its_parent",
        "a_quiet_tasks_card_is_a_row_but_not_on_the_badge",
        "a_directory_hidden_card_counts_nowhere",
        "a_held_card_is_listed_but_counts_nowhere",
        "a_handed_card_beside_a_held_one_counts",
        "a_routed_terminal_question_is_held",
        "a_supervisor_held_card_beside_an_open_one_leaves_the_row",
        "an_elicitation_makes_its_session_wait",
        "waiting_bot_home_chat_counts_beside_ordinary_agents",
    };
    const size_t count = sizeof(names) / sizeof(names[0]);
    char path[4096];
    snprintf(path, sizeof(path), "%s/needs-you/cases.json", fixtures);
    JValue *doc = load_json(path);
    JValue *cases = jget(doc, "cases");
    long version = -1;
    if (!jint(jget(doc, "version"), &version) || version != 1 || jcount(cases) != count) {
        fail("needs_you", "manifest", "version or case count differs");
    }
    size_t matched = 0;
    for (size_t i = 0; i < count; i++) {
        JValue *c = jat(cases, i);
        const char *name = jstr(jget(c, "name"));
        if (!name || strcmp(name, names[i]) != 0) {
            fail("needs_you", names[i], "case name or order differs");
            continue;
        }
        JValue *actual = project_case(persona_core_project_needs_you, jget(c, "input"));
        JValue *expected = jclone(jget(c, "expected"));
        /* The optional bot_homes field is pinned by counts/view_samples.json, not by the Agents reader. */
        if (strcmp(name, "waiting_bot_home_chat_counts_beside_ordinary_agents") == 0) {
            jset(expected, "bot_homes", jnumber(1));
        }
        if (!expected || !actual || !jequal(actual, expected)) {
            fail("needs_you", name, "complete expected object differs");
        } else {
            matched++;
            if (!jset(expected, "header", jnumber(-1)) || jequal(actual, expected)) {
                fail("needs_you", name, "wrong header not detected");
            }
        }
        if (strcmp(name, "rows_go_oldest_first") == 0) {
            /* The last card is one nanosecond after the dialog, despite its earlier local date. */
            JValue *input = jclone(jget(c, "input"));
            JValue *dialog = jat(jget(input, "sessions"), 1);
            JValue *cards = jget(input, "interactions");
            if (!jset(dialog, "state_since", jstring("2024-03-01T08:00:00.123456+08:00")) ||
                !jset(dialog, "updated_at", jstring("2024-02-29T18:30:01-05:30")) ||
                !jset(jat(cards, 0), "created_at", jstring("2024-02-29T18:30:00.123456001-05:30")) ||
                !jset(jat(cards, 1), "created_at", jstring("2024-03-01T00:00:00.123Z"))) {
                fail("needs_you", name, "cannot construct offset snapshot");
            }
            JValue *offsets = project_case(persona_core_project_needs_you, input);
            if (!offsets || !jequal(offsets, jget(c, "expected"))) {
                fail("needs_you", name, "offset timestamps changed the row order or counts");
            }
            jfree(offsets);
            jfree(input);
        }
        jfree(expected);
        jfree(actual);
    }
    jfree(doc);
    if (matched != count) fail("needs_you", "manifest", "not every case matched");
    expect_empty(persona_core_project_needs_you, "needs_you", "invalid_offset",
        "{\"sessions\":[{\"machine_id\":\"m\",\"session_id\":\"s\",\"updated_at\":\"2024-03-01T00:00:00+24:00\"}],"
        "\"interactions\":[],\"mutes\":{\"sessions\":[],\"spaces\":[],\"allowed\":[]},\"quiet\":[]}");
    expect_empty(persona_core_project_needs_you, "needs_you", "missing_fields", "{}");
    expect_empty(persona_core_project_needs_you, "needs_you", "invalid_json", "not JSON");
    expect_empty(persona_core_project_needs_you, "needs_you", "blank_session",
        "{\"sessions\":[{\"machine_id\":\"m\",\"session_id\":\"\"}],\"interactions\":[],"
        "\"mutes\":{\"sessions\":[],\"spaces\":[],\"allowed\":[]},\"quiet\":[]}");
    expect_empty(persona_core_project_needs_you, "needs_you", "invalid_utf8", "\xff");
    printf("c-abi: needs_you %zu/%zu complete objects; checked malformed inputs and wrong headers\n", matched, count);
}

/* ---------- Assistant entries: all platform lists, activity, and the complete grouped web tray ---------- */

static void check_entries(const char *fixtures, const char *manifest_path) {
    static const struct { const char *file; size_t count; int tray_only; } suites[] = {
        {"cases.json", 64, 0}, {"tray/cases.json", 13, 1},
    };
    char path[4096];
    JValue *manifest = load_json(manifest_path);
    if (jcount(manifest) != sizeof(suites) / sizeof(suites[0])) {
        fail("entries", "manifest", "missing or unexpected suite set");
        jfree(manifest);
        return;
    }
    for (size_t f = 0; f < sizeof(suites) / sizeof(suites[0]); f++) {
        const char *file = suites[f].file;
        JValue *names = jget(manifest, file);
        snprintf(path, sizeof(path), "%s/entries/%s", fixtures, file);
        JValue *doc = load_json(path);
        JValue *cases = jget(doc, "cases");
        long version = -1;
        if (!jint(jget(doc, "version"), &version) || version != 1 || jcount(names) != suites[f].count ||
            jcount(cases) != suites[f].count) {
            fail("entries", file, "version or case count differs");
            jfree(doc);
            continue;
        }
        size_t matched = 0;
        for (size_t i = 0; i < suites[f].count; i++) {
            JValue *c = jat(cases, i);
            const char *name = jstr(jget(c, "name"));
            const char *pinned = jstr(jat(names, i));
            if (!name || !pinned || strcmp(name, pinned) != 0) {
                fail("entries", file, "case name or order differs");
                continue;
            }
            JValue *actual = project_case(persona_core_project_entries, jget(c, "input"));
            JValue *expected = jget(c, "expected");
            /* Only the tray suite leaves the mobile lists unspecified. */
            JValue *got = suites[f].tray_only ? jget(actual, "tray") : actual;
            JValue *want = suites[f].tray_only ? jget(expected, "tray") : expected;
            if (!got || !want || (suites[f].tray_only && jcount(expected) != 1) || !jequal(got, want)) {
                fail("entries", name, "complete expected object differs");
            } else {
                matched++;
                JValue *wrong = jclone(want);
                JValue *tray = suites[f].tray_only ? wrong : jget(wrong, "tray");
                if (!jset(jget(tray, "running"), "n", jnumber(-1)) || jequal(got, wrong)) {
                    fail("entries", name, "wrong nested count not detected");
                }
                jfree(wrong);
            }
            jfree(actual);
        }
        if (matched != suites[f].count) fail("entries", file, "incomplete replay");
        printf("c-abi: entries/%s %zu/%zu complete results\n", file, matched, suites[f].count);
        jfree(doc);
    }
    jfree(manifest);
    expect_empty(persona_core_project_entries, "entries", "invalid_utf8", "\xff");
    expect_empty(persona_core_project_entries, "entries", "invalid_json", "not JSON");
    expect_empty(persona_core_project_entries, "entries", "missing_fields", "{}");
    expect_empty(persona_core_project_entries, "entries", "invalid_space_policy",
        "{\"conversation\":\"a\",\"main\":\"a\",\"now\":\"2026-11-10T10:00:00Z\",\"todos\":[],\"sessions\":[],"
        "\"interactions\":[],\"plans\":{},\"feed\":[],\"excluded_cross_chat_spaces\":\"local\"}");
    expect_empty(persona_core_project_entries, "entries", "invalid_time",
        "{\"conversation\":\"a\",\"main\":\"a\",\"now\":\"invalid\",\"todos\":[],\"sessions\":[],\"interactions\":[],\"plans\":{},\"feed\":[]}");
}

/* ---------- To-do triage: only the operation and input cross the ABI ---------- */

static int triage_matches(const JValue *got, const JValue *want, const char *op) {
    if (!got || !want || want->kind != J_OBJECT) return 0;
    if (strcmp(op, "triage") == 0) {
        const char *last = jstr(jget(got, "last"));
        if (!last || !*last || jcount(got) != 3) return 0;
        /* Only the activity case specifies an instant. No other fields may differ or be missing. */
        if (!jget(want, "last")) {
            return jcount(want) == 2 && jstr(jget(want, "section")) && jstr(jget(want, "rule")) &&
                   jstr(jget(got, "section")) && jstr(jget(got, "rule")) &&
                   jequal(jget(got, "section"), jget(want, "section")) && jequal(jget(got, "rule"), jget(want, "rule"));
        }
    }
    return jequal(got, want);
}

static void check_triage(const char *fixtures, const char *manifest_path) {
    static const struct { const char *file, *operation, *control; size_t count; } suites[] = {
        {"triage.json", "triage", "rule", 75}, {"groups.json", "groups", "open", 14}, {"related.json", "related", "keys", 3},
    };
    JValue *manifest = load_json(manifest_path);
    if (jcount(manifest) != sizeof(suites) / sizeof(suites[0])) {
        fail("triage", "manifest", "missing or unexpected suite set");
        jfree(manifest);
        return;
    }
    const char *seen[92];
    size_t total = 0;
    for (size_t f = 0; f < sizeof(suites) / sizeof(suites[0]); f++) {
        const char *file = suites[f].file, *op = suites[f].operation;
        char path[4096];
        snprintf(path, sizeof(path), "%s/triage/%s", fixtures, file);
        JValue *doc = load_json(path), *cases = jget(doc, "cases"), *names = jget(manifest, file);
        long version = -1;
        if (!jint(jget(doc, "version"), &version) || version != 1 || jcount(names) != suites[f].count ||
            jcount(cases) != suites[f].count) {
            fail("triage", file, "version or case count differs");
            jfree(doc);
            continue;
        }
        size_t matched = 0;
        for (size_t i = 0; i < suites[f].count; i++) {
            JValue *c = jat(cases, i);
            const char *name = jstr(jget(c, "name")), *pinned = jstr(jat(names, i));
            if (!name || !*name || !pinned || strcmp(name, pinned) || manifest_has(seen, total, pinned)) {
                fail("triage", file, "case name, uniqueness or order differs");
                continue;
            }
            seen[total++] = pinned; /* borrowed from the manifest, which outlives all three suites */
            JValue *request = jnew(J_OBJECT);
            jset(request, "operation", jstring(op));
            jset(request, "input", jclone(jget(c, "input")));
            JValue *actual = project_case(persona_core_project_triage, request);
            JValue *expected = jclone(jget(c, "expected"));
            if (strcmp(op, "groups") == 0 && !jget(expected, "cancelled")) jset(expected, "cancelled", jnumber(0));
            if (!triage_matches(actual, expected, op)) {
                fail("triage", name, "decision, ordered rows, counts or keys differ");
            } else {
                matched++;
                if (!jset(expected, suites[f].control, jnumber(-1)) || triage_matches(actual, expected, op)) {
                    fail("triage", name, "wrong expectation not detected");
                }
            }
            jfree(expected);
            jfree(actual);
            jfree(request);
        }
        if (matched != suites[f].count) fail("triage", file, "incomplete replay");
        printf("c-abi: triage/%s %zu/%zu results\n", file, matched, suites[f].count);
        jfree(doc);
    }
    jfree(manifest);
    expect_empty(persona_core_project_triage, "triage", "invalid_utf8", "\xff");
    expect_empty(persona_core_project_triage, "triage", "invalid_json", "not JSON");
    expect_empty(persona_core_project_triage, "triage", "missing_input", "{\"operation\":\"triage\"}");
    expect_empty(persona_core_project_triage, "triage", "invalid_time",
        "{\"operation\":\"groups\",\"input\":{\"now\":\"bad\",\"sessions\":[],\"todos\":[],\"include_quiet\":false}}");
}

/* ---------- sidebar chats: all five sections, including every group's color and ordered IDs ---------- */

static void check_sidebar_chats(const char *fixtures, const char *manifest_path) {
    const char *domain = "sidebar_chats";
    char path[4096];
    snprintf(path, sizeof(path), "%s/sidebar-chats/cases.json", fixtures);
    JValue *doc = load_json(path);
    JValue *cases = jget(doc, "cases");
    JValue *names = load_json(manifest_path);
    const char *operation = jstr(jget(doc, "operation"));
    long version = 0;
    size_t matched = 0;
    if (!jint(jget(doc, "schema_version"), &version) || version != 1 || !operation || strcmp(operation, domain) ||
        !cases || cases->kind != J_ARRAY || jcount(cases) != 39 || !names || names->kind != J_ARRAY || jcount(names) != 39) {
        fail(domain, "manifest", "expected version 1 and exactly 39 sidebar cases and names");
        goto done;
    }
    for (size_t i = 0; i < 39; ++i) {
        const JValue *c = jat(cases, i);
        const char *name = jstr(jget(c, "name"));
        if (!name || !*name || !jequal(jget(c, "name"), jat(names, i))) {
            fail(domain, "manifest", "case name or order differs");
            continue;
        }
        for (size_t j = 0; j < i; ++j) {
            if (jequal(jat(names, i), jat(names, j))) fail(domain, name, "duplicate case");
        }
        JValue *actual = project_case(persona_core_project_sidebar_chats, jget(c, "input"));
        const JValue *expected = jget(c, "expected");
        if (!actual || !expected || expected->kind != J_OBJECT || jcount(expected) != 5 || !jequal(actual, expected)) {
            fail(domain, name, "ordered sections differ");
        } else {
            ++matched;
            JValue *wrong = jclone(expected);
            JValue *group = jat(jget(wrong, "groups"), 0);
            jpush(jget(group ? group : wrong, group ? "chats" : "recent"), jstring("extra"));
            if (!wrong || jequal(actual, wrong)) fail(domain, name, "extra row not detected");
            jfree(wrong);
        }
        jfree(actual);
    }
    expect_empty(persona_core_project_sidebar_chats, domain, "invalid_utf8", "\xff");
    expect_empty(persona_core_project_sidebar_chats, domain, "invalid_json", "not JSON");
    expect_empty(persona_core_project_sidebar_chats, domain, "missing_fields", "{}");
    expect_empty(persona_core_project_sidebar_chats, domain, "negative_limit",
        "{\"assistant\":{\"machine_id\":\"hub\"},\"conversations\":[],\"recent_limit\":-1}");
    expect_empty(persona_core_project_sidebar_chats, domain, "blank_id",
        "{\"assistant\":{\"machine_id\":\"hub\"},\"conversations\":[{\"machine_id\":\"hub\",\"session_id\":\"\",\"state\":\"idle\"}]}");
done:
    if (matched != 39) fail(domain, "cases.json", "incomplete replay");
    printf("c-abi: sidebar-chats/cases.json %zu/39 complete ordered sections\n", matched);
    jfree(names);
    jfree(doc);
}

/* ---------- folded work: exact ordered names, never expectations in the input ---------- */

static int fold_manifest_matches(const JValue *names, const JValue *cases, size_t count) {
    if (!names || names->kind != J_ARRAY || jcount(names) != count ||
        !cases || cases->kind != J_ARRAY || jcount(cases) != count) return 0;
    for (size_t i = 0; i < count; ++i) {
        const JValue *name = jat(names, i), *actual = jget(jat(cases, i), "name");
        if (!jstr(name) || !*jstr(name) || !jstr(actual) || !jequal(name, actual)) return 0;
        for (size_t j = 0; j < i; ++j) if (jequal(name, jat(names, j))) return 0;
    }
    return 1;
}

/* ---------- exact ordered names, unique within each section ---------- */

static int ordered_manifest_matches(const JValue *cases, const JValue *names, size_t count) {
    if (!cases || cases->kind != J_ARRAY || jcount(cases) != count ||
        !names || names->kind != J_ARRAY || jcount(names) != count) return 0;
    for (size_t i = 0; i < count; ++i) {
        const JValue *name = jget(jat(cases, i), "name");
        if (!jstr(name) || !*jstr(name) || !jequal(name, jat(names, i))) return 0;
        for (size_t j = 0; j < i; ++j) if (jequal(name, jat(names, j))) return 0;
    }
    return 1;
}

static void check_fold_summary(const char *fixtures, const JValue *manifest, const char *domain,
                               const char *key, size_t count, Projection project) {
    char path[4096];
    snprintf(path, sizeof(path), "%s/%s/cases.json", fixtures, domain);
    JValue *doc = load_json(path);
    const JValue *cases = jget(doc, "cases"), *names = jget(manifest, domain);
    long version = 0;
    size_t matched = 0;
    if (!jint(jget(doc, "version"), &version) || version != 1 || !fold_manifest_matches(names, cases, count)) {
        fail(domain, "manifest", "version, case names or order differ");
        jfree(doc);
        return;
    }
    JValue *swapped = jclone(names);
    if (swapped) {
        JValue *first = jat(swapped, 0);
        swapped->u.array.items[0] = jat(swapped, 1);
        swapped->u.array.items[1] = first;
    }
    if (!swapped || fold_manifest_matches(swapped, cases, count)) fail(domain, "manifest", "swap not detected");
    jfree(swapped);
    for (size_t i = 0; i < count; ++i) {
        const JValue *c = jat(cases, i), *expected = jget(c, "expected");
        const char *name = jstr(jat(names, i));
        JValue *actual = project_case(project, jget(c, "input"));
        if (!actual || !jget(expected, key) || jget(expected, key)->kind != J_ARRAY || !jequal(actual, expected)) {
            fail(domain, name, "complete ordered summary differs");
        } else {
            ++matched;
            JValue *wrong = jclone(expected);
            jpush(jget(wrong, key), jnew(J_OBJECT));
            if (!wrong || jequal(actual, wrong)) fail(domain, name, "extra row not detected");
            jfree(wrong);
        }
        jfree(actual);
    }
    expect_empty(project, domain, "invalid_utf8", "\xff");
    expect_empty(project, domain, "invalid_json", "not JSON");
    expect_empty(project, domain, "missing_items", "{}");
    expect_empty(project, domain, "positional_run", "[[]]");
    expect_empty(project, domain, "invalid_item", "{\"items\":[{}]}");
    expect_empty(project, domain, "expected_in_input", "{\"items\":[],\"expected\":{}}");
    if (matched != count) fail(domain, "cases.json", "incomplete replay");
    printf("c-abi: %s/cases.json %zu/%zu complete ordered summaries\n", domain, matched, count);
    jfree(doc);
}

static void reject_swapped_names(const char *domain, const char *suite, const JValue *cases, const JValue *names) {
    JValue *swapped = jclone(names);
    if (!swapped || jcount(swapped) < 2) {
        fail(domain, suite, "cannot copy manifest");
        jfree(swapped);
        return;
    }
    JValue *first = jat(swapped, 0);
    swapped->u.array.items[0] = jat(swapped, 1);
    swapped->u.array.items[1] = first;
    if (ordered_manifest_matches(cases, swapped, jcount(names))) fail(domain, suite, "wrong name order not detected");
    jfree(swapped);
}

static void check_display_errors(Projection project, const char *domain);

/* The bot fixture cases mix inputs and expectations. Only pass the two input fields of each
 * operation, plus its tag and the chat service's registered machine, never a fixture answer. */
static void check_agent_summaries(const char *fixtures, const char *manifest_path) {
    static const struct {
        const char *suite, *file, *first, *second, *answer, *probe;
        size_t count;
    } suites[] = {
        {"row", "agent-bots/rows.json", "computer", "roster", "row", "title", 8},
        {"order", "agent-bots/order.json", "rows", "pins", NULL, "needsYou", 2},
        {"chats", "agent-bots/chats.json", "node", "mayCreate", "response", "canCreate", 3},
        {"attention", "attention/cases.json", NULL, NULL, "expected", "needs_you", 6},
    };
    JValue *manifest = load_json(manifest_path);
    if (!manifest || manifest->kind != J_OBJECT || jcount(manifest) != 4) {
        fail("agent summaries", "manifest", "expected exactly four suites");
        jfree(manifest);
        return;
    }
    for (size_t s = 0; s < 4; ++s) {
        const char *suite = suites[s].suite;
        int bots = suites[s].first != NULL;
        Projection project = bots ? persona_core_project_agent_bots : persona_core_project_attention;
        char path[4096];
        snprintf(path, sizeof(path), "%s/%s", fixtures, suites[s].file);
        JValue *doc = load_json(path);
        const JValue *cases = bots ? doc : jget(doc, "cases"), *names = jget(manifest, suite);
        long version;
        if ((!bots && (!jint(jget(doc, "version"), &version) || version != 1)) ||
            !ordered_manifest_matches(cases, names, suites[s].count)) {
            fail(suite, "manifest", "version, names, count or order differs");
            jfree(doc);
            continue;
        }
        reject_swapped_names("agent summaries", suite, cases, names);
        size_t matched = 0;
        for (size_t i = 0; i < suites[s].count; ++i) {
            const JValue *c = jat(cases, i);
            const char *name = jstr(jat(names, i));
            JValue *request = bots ? jnew(J_OBJECT) : jclone(jget(c, "input"));
            JValue *expected = suites[s].answer ? jclone(jget(c, suites[s].answer)) : jnew(J_OBJECT);
            if (bots) {
                jset(request, "operation", jstring(suite));
                jset(request, suites[s].first, jclone(jget(c, suites[s].first)));
                jset(request, suites[s].second, jclone(jget(c, suites[s].second)));
                if (strcmp(suite, "chats") == 0) jset(request, "machineId", jstring("studio"));
                if (!suites[s].answer) {
                    jset(expected, "order", jclone(jget(c, "order")));
                    jset(expected, "needsYou", jclone(jget(c, "needsYou")));
                }
            }
            JValue *actual = project_case(project, request);
            if (!actual || !expected || !jequal(actual, expected)) fail(suite, name, "complete result differs");
            else ++matched;
            if (!jset(expected, suites[s].probe, jnew(J_NULL)) || (actual && jequal(actual, expected)))
                fail(suite, name, "wrong expectation not detected");
            jfree(request);
            jfree(expected);
            jfree(actual);
        }
        if (matched != suites[s].count) fail(suite, "cases", "incomplete replay");
        printf("c-abi: %s %zu/%zu complete results\n", suites[s].file, matched, suites[s].count);
        jfree(doc);
    }
    jfree(manifest);
    check_display_errors(persona_core_project_agent_bots, "agent_bots");
    check_display_errors(persona_core_project_attention, "attention");
    expect_empty(persona_core_project_agent_bots, "agent_bots", "missing_grant",
                 "{\"operation\":\"chats\",\"machineId\":\"m\",\"node\":{\"bot_id\":\"b\",\"chats\":[]}}");
    expect_empty(persona_core_project_attention, "attention", "invalid_cap",
                 "{\"sessions\":[],\"interactions\":[],\"mutes\":{\"spaces\":[],\"sessions\":[]},\"cap\":-1}");
}

/* Both policies return the fixture's exact JSON, including a bare class string or an empty title key. */
static void check_link_and_title(const char *fixtures, const char *manifest_path) {
    static const struct {
        const char *domain, *file;
        size_t count;
        Projection project;
    } suites[] = {
        {"link-routing", "url-classification.json", 50, persona_core_project_link_routing},
        {"permission-title", "cases.json", 16, persona_core_project_permission_title},
    };
    JValue *manifest = load_json(manifest_path);
    if (!manifest || manifest->kind != J_OBJECT || jcount(manifest) != 2) {
        fail("link and title", "manifest", "expected two suites");
        jfree(manifest);
        return;
    }
    for (size_t s = 0; s < sizeof(suites) / sizeof(suites[0]); ++s) {
        const char *domain = suites[s].domain;
        Projection project = suites[s].project;
        const int link = project == persona_core_project_link_routing;
        char path[4096];
        snprintf(path, sizeof(path), "%s/%s/%s", fixtures, domain, suites[s].file);
        JValue *doc = load_json(path);
        const JValue *cases = jget(doc, "cases"), *names = jget(manifest, domain);
        long version = 0;
        if (!jint(jget(doc, "version"), &version) || version != 1 ||
            !ordered_manifest_matches(cases, names, suites[s].count)) {
            fail(domain, "manifest", "version, names or order differ");
            jfree(doc);
            continue;
        }
        reject_swapped_names(domain, suites[s].file, cases, names);
        size_t matched = 0;
        for (size_t i = 0; i < suites[s].count; ++i) {
            const JValue *row = jat(cases, i), *expected = jget(row, "expected");
            const char *name = jstr(jat(names, i));
            JValue *request = link ? jnew(J_OBJECT) : jclone(jget(row, "input"));
            if (link && !jset(request, "url", jclone(jget(row, "url")))) fail(domain, name, "missing URL");
            JValue *actual = project_case(project, request);
            if (!actual || !jstr(link ? expected : jget(expected, "key")) || !jequal(actual, expected)) {
                fail(domain, name, "complete result differs");
            } else {
                ++matched;
                JValue *wrong = link ? jstring("wrong") : jclone(expected);
                if (!wrong || (!link && !jset(wrong, "key", jstring("wrong"))) || jequal(actual, wrong))
                    fail(domain, name, "wrong classification or title not detected");
                jfree(wrong);
            }
            jfree(actual);
            jfree(request);
        }
        expect_empty(project, domain, "invalid_utf8", "\xff");
        expect_empty(project, domain, "invalid_json", "not JSON");
        expect_empty(project, domain, "positional", link ? "[\"\"]" : "[\"\",\"\"]");
        expect_empty(project, domain, "bad_field", link ? "{}" : "{\"command\":false}");
        expect_empty(project, domain, "injected_result", link ? "{\"url\":\"\",\"expected\":\"public\"}" : "{\"key\":\"\"}");
        if (matched != suites[s].count) fail(domain, suites[s].file, "incomplete replay");
        printf("c-abi: %s %zu/%zu complete results; swapped manifest rejected\n", domain, matched, suites[s].count);
        jfree(doc);
    }
    jfree(manifest);
}

/* Current readers remove the named frozen copy, then append the split row. Never
 * substitute just the expected line: replay the replacement's own input, too. */
static JValue *current_injected(const char *fixtures, const JValue *base) {
    char path[4096];
    snprintf(path, sizeof(path), "%s/injected/split/lost_tasks.json", fixtures);
    JValue *split = load_json(path);
    const JValue *replaces = jget(split, "replaces"), *rows = jget(split, "cases");
    const JValue *name = jat(replaces, 0), *replacement = jat(rows, 0);
    JValue *current = NULL;
    long version = 0;
    if (jint(jget(split, "version"), &version) && version == 1 &&
        base && base->kind == J_ARRAY && jcount(base) == 18 && jcount(replaces) == 1 && jcount(rows) == 1 &&
        jstr(name) && !strcmp(jstr(name), "system_lost_tasks") && jstr(jget(replacement, "name")) &&
        jequal(name, jget(replacement, "name")) && jstr(jget(jat(base, 11), "name")) &&
        jequal(name, jget(jat(base, 11), "name"))) {
        current = jnew(J_ARRAY);
        for (size_t i = 0; i < jcount(base); ++i) {
            const JValue *row = jat(base, i);
            if (!jstr(jget(row, "name"))) break;
            if (!jequal(name, jget(row, "name"))) jpush(current, jclone(row));
        }
        jpush(current, jclone(replacement));
    }
    jfree(split);
    return current;
}

static void check_injected_and_star(const char *fixtures, const char *manifest_path) {
    JValue *manifest = load_json(manifest_path);
    if (!manifest || manifest->kind != J_OBJECT || jcount(manifest) != 2) {
        fail("injected and star", "manifest", "expected two suites");
        jfree(manifest);
        return;
    }
    for (int star = 0; star <= 1; ++star) {
        const char *domain = star ? "star-prompt" : "injected";
        Projection project = star ? persona_core_project_star_prompt : persona_core_project_injected;
        const size_t count = star ? 13 : 18;
        char path[4096];
        snprintf(path, sizeof(path), "%s/%s/cases.json", fixtures, domain);
        JValue *doc = load_json(path);
        const JValue *base = jget(doc, "cases"), *names = jget(manifest, domain);
        JValue *current = star ? NULL : current_injected(fixtures, base);
        const JValue *cases = star ? base : current;
        long version = 0;
        if (!jint(jget(doc, "version"), &version) || version != 1 || !ordered_manifest_matches(cases, names, count)) {
            fail(domain, "manifest", "version, split, names or order differ");
        } else {
            reject_swapped_names(domain, "cases.json", cases, names);
            if (!star && ordered_manifest_matches(base, names, count)) fail(domain, "split", "frozen order passed");
            size_t matched = 0;
            for (size_t i = 0; i < count; ++i) {
                const JValue *row = jat(cases, i), *expected = jget(row, "expected");
                const char *name = jstr(jat(names, i));
                JValue *input = star ? jnew(J_OBJECT) : jclone(jget(row, "input"));
                if (star && (!jset(input, "state", jclone(jget(row, "state"))) ||
                             !jset(input, "now", jclone(jget(row, "now"))) ||
                             !jset(input, "event", jclone(jget(row, "event"))))) fail(domain, name, "missing input");
                JValue *actual = project_case(project, input);
                /* Parsed JSON null is a J_NULL node. A missing or empty buffer is NULL. */
                if (!actual || !expected || !jequal(actual, expected)) {
                    fail(domain, name, "complete result differs");
                } else {
                    ++matched;
                    JValue *wrong = expected->kind == J_NULL ? jnew(J_OBJECT) : jclone(expected);
                    if (!jset(wrong, star ? "toast" : "line", jstring("wrong")) || jequal(actual, wrong))
                        fail(domain, name, "wrong expectation not detected");
                    jfree(wrong);
                }
                jfree(actual);
                jfree(input);
            }
            printf("c-abi: %s %zu/%zu complete results; swapped manifest rejected\n", domain, matched, count);
        }
        expect_empty(project, domain, "invalid_utf8", "\xff");
        expect_empty(project, domain, "invalid_json", "not JSON");
        expect_empty(project, domain, "positional", star ? "[0,{},null]" : "[\"\"]");
        expect_empty(project, domain, "duplicate", star ?
                     "{\"now\":1,\"now\":2,\"event\":null,\"state\":{\"launches\":0,\"threshold\":20,\"snoozedUntil\":null,"
                     "\"pillHidden\":false,\"done\":false,\"welcomed\":false}}" : "{\"text\":\"\",\"text\":\"\"}");
        jfree(current);
        jfree(doc);
    }
    jfree(manifest);
}

static void check_owner_paths(const char *fixtures) {
    const char *domain = "deep-links/owner-paths";
    char path[4096];
    snprintf(path, sizeof(path), "%s/deep-links/owner-paths.json", fixtures);
    JValue *doc = load_json(path);
    const JValue *rows = jget(doc, "parse");
    long version = 0;
    size_t matched = 0;
    if (!jint(jget(doc, "version"), &version) || version != 1 || jcount(rows) != 12)
        fail(domain, "fixtures", "expected version 1 with 12 cases");
    for (size_t i = 0; i < jcount(rows); ++i) {
        const JValue *c = jat(rows, i);
        const char *name = jstr(jget(c, "name"));
        JValue *request = jnew(J_OBJECT), *expected = jnew(J_OBJECT);
        jset(request, "operation", jstring("parse"));
        jset(request, "url", jclone(jget(c, "url")));
        jset(request, "hubs", jnew(J_ARRAY));
        jset(expected, "page", jclone(jget(c, "page")));
        if (jget(c, "reason")) jset(expected, "reason", jclone(jget(c, "reason")));
        JValue *actual = project_case(persona_core_project_deep_links, request);
        if (!name || !actual || !jequal(actual, expected)) fail(domain, name ? name : "case", "page differs");
        else ++matched;
        jfree(request);
        jfree(actual);
        jfree(expected);
    }
    expect_empty(persona_core_project_deep_links, domain, "unknown_kind",
                 "{\"operation\":\"build\",\"page\":{\"page\":\"knowledge\",\"kind\":\"future\"}}");
    printf("c-abi: %s %zu/12 complete results\n", domain, matched);
    jfree(doc);
}

static void check_card_actions(const char *fixtures, const char *manifest_path) {
    const char *domain = "card-actions";
    static const char *const extra[] = {"supervisor-is-current", "expired-owner-does-not-fall-through",
        "dismissal-is-the-same-instant", "review-required-without-secondary-actions"};
    JValue *names = load_json(manifest_path);
    for (int supplemental = 0; supplemental < 2; ++supplemental) {
        const char *file = supplemental ? "leader-and-review.json" : "cases.json";
        const size_t count = supplemental ? sizeof(extra) / sizeof(*extra) : 33;
        char path[4096];
        snprintf(path, sizeof(path), "%s/card-actions/%s", fixtures, file);
        JValue *doc = load_json(path);
        const JValue *cases = jget(doc, "cases");
        long version = 0;
        if (!jint(jget(doc, "schema_version"), &version) || version != 1 || jcount(cases) != count ||
            (!supplemental && !ordered_manifest_matches(cases, names, count))) {
            fail(domain, file, "version, case name, order or count differs");
            jfree(doc);
            continue;
        }
        if (!supplemental) reject_swapped_names(domain, file, cases, names);
        size_t matched = 0;
        for (size_t i = 0; i < count; ++i) {
            const JValue *c = jat(cases, i), *expected = jget(c, "expected");
            const char *name = jstr(jget(c, "name"));
            JValue *actual = project_case(persona_core_project_card_actions, jget(c, "input"));
            if (!name || (supplemental && strcmp(name, extra[i])) || !expected || expected->kind != J_OBJECT ||
                !actual || !jequal(actual, expected)) {
                fail(domain, name ? name : file, "name or complete card differs");
            } else {
                ++matched;
                JValue *wrong = jclone(expected);
                if (!jset(wrong, "card_class", jstring("wrong")) || jequal(actual, wrong))
                    fail(domain, name, "wrong card class not detected");
                jfree(wrong);
            }
            jfree(actual);
        }
        printf("c-abi: %s/%s %zu/%zu complete results\n", domain, file, matched, count);
        jfree(doc);
    }
    jfree(names);
    expect_empty(persona_core_project_card_actions, domain, "invalid_utf8", "\xff");
    expect_empty(persona_core_project_card_actions, domain, "invalid_json", "not JSON");
    expect_empty(persona_core_project_card_actions, domain, "missing_kind", "{\"shape\":\"interaction\",\"interaction\":{}}");
    expect_empty(persona_core_project_card_actions, domain, "positional", "{\"shape\":\"decision\",\"facts\":[],\"expired\":false}");
    expect_empty(persona_core_project_card_actions, domain, "injected_result", "{\"shape\":\"reply_draft\",\"expected\":{}}");
}

static void check_display_errors(Projection project, const char *domain) {
    PersonaCoreBytes empty = project(NULL, 0);
    if (empty.data || empty.length || empty.capacity) fail(domain, "null", "expected an empty buffer");
    persona_core_bytes_free(empty);
    expect_empty(project, domain, "empty", "");
    expect_empty(project, domain, "invalid_utf8", "\xff");
    expect_empty(project, domain, "invalid_json", "not JSON");
    expect_empty(project, domain, "missing", "{}");
    expect_empty(project, domain, "positional", "[\"a.rs\"]");
}

/* The view replay consumes only {given,when}; the label replay takes input as-is. Neither
 * receives the case name or answer. Compare whole payloads, including row and card order. */
static void check_counts(const char *fixtures, const char *manifest_path) {
    static const struct { const char *domain, *file; size_t count; Projection project; } suites[] = {
        {"counts_views", "counts/views.json", 14, persona_core_project_counts_views},
        {"token_count", "token-count/cases.json", 26, persona_core_project_token_count},
    };
    JValue *manifest = load_json(manifest_path);
    if (jcount(manifest) != 2) fail("counts", "manifest", "expected two suites");
    for (size_t s = 0; s < sizeof(suites) / sizeof(*suites); ++s) {
        const char *domain = suites[s].domain, *file = suites[s].file;
        const int views = suites[s].project == persona_core_project_counts_views;
        char path[4096];
        snprintf(path, sizeof(path), "%s/%s", fixtures, file);
        JValue *doc = load_json(path);
        const JValue *cases = jget(doc, "cases"), *names = jget(manifest, domain);
        long version = 0;
        if (!jint(jget(doc, "version"), &version) || version != 1 ||
            !ordered_manifest_matches(cases, names, suites[s].count)) {
            fail(domain, file, "version, case name or order differs");
            jfree(doc);
            continue;
        }
        reject_swapped_names(domain, file, cases, names);
        size_t matched = 0;
        for (size_t i = 0; i < suites[s].count; ++i) {
            const JValue *c = jat(cases, i), *expected = jget(c, views ? "then" : "expected");
            const char *name = jstr(jat(names, i));
            JValue *request = views ? jnew(J_OBJECT) : jclone(jget(c, "input"));
            if (views) {
                jset(request, "given", jclone(jget(c, "given")));
                jset(request, "when", jclone(jget(c, "when")));
            }
            JValue *actual = project_case(suites[s].project, request);
            if (!actual || !expected || !jequal(actual, expected)) {
                fail(domain, name, "complete projection differs");
            } else {
                ++matched;
                JValue *wrong = jclone(expected);
                if (views) jset(jget(wrong, "totals"), "absent", jnumber(0));
                else jset(wrong, "text", jstring("wrong"));
                if (!wrong || jequal(actual, wrong)) fail(domain, name, "wrong result not detected");
                jfree(wrong);
            }
            jfree(actual);
            jfree(request);
        }
        printf("c-abi: %s %zu/%zu complete results; swapped manifest rejected\n", file, matched, suites[s].count);
        jfree(doc);
        check_display_errors(suites[s].project, domain);
    }
    jfree(manifest);
    expect_empty(persona_core_project_counts_views, "counts_views", "unknown_event",
                 "{\"given\":{\"kept\":[]},\"when\":{\"event\":\"unknown\",\"hub\":\"h\"}}");
    expect_empty(persona_core_project_counts_views, "counts_views", "missing_manager",
                 "{\"given\":{\"kept\":[]},\"when\":{\"event\":\"leftRoster\",\"hub\":\"h\"}}");
    expect_empty(persona_core_project_counts_views, "counts_views", "injected_result",
                 "{\"given\":{\"kept\":[]},\"when\":{\"event\":\"signedOut\",\"hub\":\"h\"},\"then\":{}}");
    expect_empty(persona_core_project_token_count, "token_count", "fraction", "{\"tokens\":1.5}");
    expect_empty(persona_core_project_token_count, "token_count", "overflow", "{\"tokens\":9223372036854775808}");
    expect_empty(persona_core_project_token_count, "token_count", "positional", "[123]");
    expect_empty(persona_core_project_token_count, "token_count", "injected_result", "{\"tokens\":1,\"text\":\"2\"}");
}

static void check_model_names(const char *fixtures) {
    const char *domain = "model-names";
    static const struct { const char *op, *field; size_t count; } suites[] = {
        {"display", "id", 56}, {"same", "picked", 31}, {"compact", "input", 77}
    };
    char path[4096];
    snprintf(path, sizeof(path), "%s/model-names/names.json", fixtures);
    JValue *doc = load_json(path);
    long version = 0;
    if (!jint(jget(doc, "version"), &version) || version != 1) fail(domain, "version", "expected version 1");
    for (size_t s = 0; s < sizeof(suites) / sizeof(*suites); ++s) {
        const char *op = suites[s].op;
        const JValue *rows = jget(doc, op);
        size_t matched = 0;
        if (jcount(rows) != suites[s].count) fail(domain, op, "wrong row count");
        for (size_t i = 0; i < jcount(rows); ++i) {
            const JValue *row = jat(rows, i);
            const char *ref = jstr(jat(row, 0));
            int same = !strcmp(op, "same"), display = !strcmp(op, "display");
            if (!ref || jcount(row) != (same || display ? 3u : 2u) || !jstr(jat(row, 1)) ||
                (display && !jstr(jat(row, 2))) || (same && jat(row, 2)->kind != J_BOOL)) {
                fail(domain, op, "invalid fixture row");
                continue;
            }
            JValue *request = jnew(J_OBJECT);
            jset(request, "operation", jstring(op));
            jset(request, suites[s].field, jclone(jat(row, 0)));
            if (same) jset(request, "answered", jclone(jat(row, 1)));
            JValue *expected = display ? jnew(J_OBJECT) : jclone(jat(row, same ? 2 : 1));
            if (display) {
                jset(expected, "name", jclone(jat(row, 1)));
                jset(expected, "context", jclone(jat(row, 2)));
            }
            JValue *actual = project_case(persona_core_project_model_names, request);
            if (!actual || !expected || !jequal(actual, expected)) fail(domain, ref, op);
            else ++matched;
            JValue *wrong;
            if (display) {
                wrong = jclone(expected);
                jset(wrong, "context", jstring("wrong"));
            } else {
                wrong = same ? jbool_value(!jat(row, 2)->u.boolean) : jstring("wrong");
            }
            if (!wrong || (actual && jequal(actual, wrong))) fail(domain, op, "wrong result not detected");
            jfree(wrong);
            jfree(actual);
            jfree(expected);
            jfree(request);
        }
        printf("c-abi: %s/%s %zu/%zu complete results\n", domain, op, matched, suites[s].count);
    }
    jfree(doc);
    check_display_errors(persona_core_project_model_names, domain);
    expect_empty(persona_core_project_model_names, domain, "unknown", "{\"operation\":\"unknown\"}");
    expect_empty(persona_core_project_model_names, domain, "missing_answer", "{\"operation\":\"same\",\"picked\":\"x\"}");
    expect_empty(persona_core_project_model_names, domain, "injected", "{\"operation\":\"compact\",\"input\":\"x\",\"expected\":\"X\"}");
}

static size_t check_file_name(const char *name, const JValue *row) {
    if (!name) { fail("file-kinds", "name", "invalid fixture name"); return 0; }
    JValue *request = jnew(J_OBJECT), *expected = jnew(J_OBJECT);
    jset(request, "name", jstring(name));
    jset(expected, "kind", row ? jclone(jget(row, "kind")) : jstring("other"));
    jset(expected, "color", row ? jclone(jget(row, "color")) : jnew(J_NULL));
    JValue *actual = project_case(persona_core_project_file_kinds, request);
    int matched = actual && jequal(actual, expected);
    if (!matched) fail("file-kinds", name, "kind or color differs");
    if (!jset(expected, "color", jstring("wrong")) || (actual && jequal(actual, expected)))
        fail("file-kinds", name, "wrong color not detected");
    jfree(actual);
    jfree(expected);
    jfree(request);
    return matched;
}

static void check_file_kinds(const char *fixtures) {
    const char *domain = "file-kinds";
    char path[4096];
    snprintf(path, sizeof(path), "%s/file-kinds/kinds.json", fixtures);
    JValue *doc = load_json(path);
    const JValue *kinds = jget(doc, "kinds"), *other = jget(doc, "other");
    long version = 0;
    if (!jint(jget(doc, "version"), &version) || version != 1 || jcount(kinds) != 14 || jcount(other) != 10)
        fail(domain, "fixture", "version or count differs");
    size_t matched = 0;
    for (size_t i = 0; i < jcount(kinds); ++i) {
        const JValue *row = jat(kinds, i), *extensions = jget(row, "extensions");
        if (!jcount(extensions) || !jstr(jget(row, "kind")) || !jget(row, "color")) fail(domain, "row", "invalid kind");
        for (size_t j = 0; j < jcount(extensions); ++j) {
            const char *ext = jstr(jat(extensions, j));
            char name[256];
            if (!ext || !*ext || strlen(ext) >= sizeof(name) - sizeof("/work/Notes 2.")) {
                fail(domain, "extension", "invalid extension");
                continue;
            }
            snprintf(name, sizeof(name), "a.%s", ext);
            matched += check_file_name(name, row);
            snprintf(name, sizeof(name), "/work/Notes 2.%s", ext);
            for (char *p = strrchr(name, '.') + 1; *p; ++p) {
                if (*p >= 'a' && *p <= 'z') *p -= 'a' - 'A';
            }
            matched += check_file_name(name, row);
        }
    }
    if (matched != 2 * 208) fail(domain, "extensions", "expected both spellings of 208 extensions");
    for (size_t i = 0; i < jcount(other); ++i) matched += check_file_name(jstr(jat(other, i)), NULL);
    printf("c-abi: %s %zu/426 complete results\n", domain, matched);
    jfree(doc);
    check_display_errors(persona_core_project_file_kinds, domain);
    expect_empty(persona_core_project_file_kinds, domain, "wrong_type", "{\"name\":false}");
    expect_empty(persona_core_project_file_kinds, domain, "injected", "{\"name\":\"x.key\",\"kind\":\"code\"}");
}

static void check_tool_names(const char *fixtures, const char *manifest_path) {
    const char *domain = "tool-names";
    char path[4096];
    snprintf(path, sizeof(path), "%s/tool-names/cases.json", fixtures);
    JValue *doc = load_json(path), *names = load_json(manifest_path);
    const JValue *cases = jget(doc, "cases");
    long version = 0;
    if (!jint(jget(doc, "version"), &version) || version != 1 || !ordered_manifest_matches(cases, names, 81)) {
        fail(domain, "manifest", "version, case name, order or count differs");
        jfree(doc);
        jfree(names);
        return;
    }
    reject_swapped_names(domain, "manifest", cases, names);
    size_t matched = 0;
    for (size_t i = 0; i < 81; ++i) {
        const JValue *c = jat(cases, i), *expected = jget(c, "expected");
        const char *name = jstr(jat(names, i));
        JValue *request = jnew(J_OBJECT);
        static const char *const keys[] = {"check", "input", "tool", "skipping"};
        for (size_t k = 0; k < sizeof(keys) / sizeof(*keys); ++k) {
            const JValue *v = jget(c, keys[k]);
            if (v && !jset(request, keys[k], jclone(v))) fail(domain, name, "cannot build request");
        }
        JValue *actual = project_case(persona_core_project_tool_names, request);
        if (!actual || !expected || !jequal(actual, expected)) {
            fail(domain, name, "complete projection differs");
        } else {
            ++matched;
            JValue *wrong = expected->kind == J_ARRAY ? jclone(expected) : jstring("wrong");
            if (wrong && wrong->kind == J_ARRAY) jpush(wrong, jnew(J_OBJECT));
            if (!wrong || jequal(actual, wrong)) fail(domain, name, "wrong expectation not detected");
            jfree(wrong);
        }
        jfree(actual);
        jfree(request);
    }
    jfree(doc);
    jfree(names);
    expect_empty(persona_core_project_tool_names, domain, "invalid_utf8", "\xff");
    expect_empty(persona_core_project_tool_names, domain, "invalid_json", "{");
    expect_empty(persona_core_project_tool_names, domain, "unknown", "{\"check\":\"future\",\"input\":{}}");
    expect_empty(persona_core_project_tool_names, domain, "missing_tool", "{\"check\":\"command_line\",\"input\":{}}");
    expect_empty(persona_core_project_tool_names, domain, "bad_skip", "{\"check\":\"arguments\",\"input\":{},\"skipping\":[4]}");
    expect_empty(persona_core_project_tool_names, domain, "injected_result", "{\"check\":\"subject\",\"input\":{},\"expected\":null}");
    printf("c-abi: %s %zu/81 complete results, swapped manifest rejected\n", domain, matched);
}

/* ---------- filed to-dos, preference scope and ambiguous file types ---------- */

static int text_is(const JValue *value, const char *text) {
    return jstr(value) && value->u.string.length == strlen(text) && !strcmp(jstr(value), text);
}

/* Like TodoCountsFallbackTests.filed: the only fact from order is the section of each listed ID. */
static JValue *filed_request(const JValue *input, const JValue *order) {
    const JValue *todos = jget(input, "todos");
    if (!todos || todos->kind != J_ARRAY || (order && order->kind != J_OBJECT)) return NULL;
    size_t placed = 0;
    for (size_t i = 0; i < jcount(order); ++i) {
        const JValue *ids = order->u.object.members[i].value;
        if (!ids || ids->kind != J_ARRAY) return NULL;
        placed += jcount(ids);
    }
    if (placed != jcount(todos)) return NULL;
    JValue *request = jnew(J_OBJECT), *rows = jnew(J_ARRAY);
    jset(request, "rows", rows);
    if (jget(input, "projects")) jset(request, "projects", jclone(jget(input, "projects")));
    for (size_t i = 0; i < jcount(todos); ++i) {
        const JValue *todo = jat(todos, i), *id = jget(todo, "id"), *done = jget(todo, "done_at");
        const char *section = NULL;
        for (size_t j = 0; j < jcount(order); ++j) {
            const JMember *entry = &order->u.object.members[j];
            for (size_t k = 0; k < jcount(entry->value); ++k) {
                if (!id || !jat(entry->value, k) || !jequal(id, jat(entry->value, k))) continue;
                if (section) { jfree(request); return NULL; }
                section = entry->key;
            }
        }
        if (!section) { jfree(request); return NULL; }
        const JValue *ask = jget(todo, "ask"), *brief = jget(ask, "for_briefing"), *delivery = jget(todo, "delivery");
        const JValue *state = jget(delivery, "state"), *asked = jget(ask, "asked_at");
        int held = 0;
        int deferred = text_is(jget(ask, "outcome"), "decide") && jbool(brief, &held) && held;
        int completed = done && done->kind != J_NULL;
        JValue *row = jnew(J_OBJECT);
        jset(row, "id", jclone(id));
        jset(row, "section", jstring(section));
        jset(row, "quiet", jclone(jget(todo, "quiet")));
        jset(row, "closed", jbool_value(completed && (!strcmp(section, "done") || !strcmp(section, "just_finished"))));
        jset(row, "reason", jstring(deferred ? "can_wait" : ask ? "owner_decides" : "rest"));
        jset(row, "ask_present", jbool_value(!completed && jstr(asked) && *jstr(asked)));
        jset(row, "supervision_needs_user", jbool_value(text_is(jget(jget(todo, "supervision"), "state"), "needs_user")));
        jset(row, "delivery_owner", jbool_value(text_is(jget(delivery, "unblock"), "user") &&
            (text_is(state, "pr") || text_is(state, "merged") || text_is(state, "off"))));
        if (brief) jset(row, "for_briefing", jclone(brief));
        if (jget(todo, "part_of")) jset(row, "part_of", jclone(jget(todo, "part_of")));
        if (jget(todo, "project")) jset(row, "project", jclone(jget(todo, "project")));
        jpush(rows, row);
    }
    return request;
}

static int check_filed_row(const JValue *example) {
    const JValue *expected = jget(example, "expected"), *places = jget(expected, "places"), *counts = jget(expected, "counts");
    JValue *request = filed_request(jget(example, "input"), jget(expected, "order"));
    JValue *actual = project_case(persona_core_project_todo_counts, request);
    int ok = actual && places && counts && jget(actual, "counts") && jequal(actual, places) && jequal(jget(actual, "counts"), counts);
    if (ok) {
        JValue *wrong = jclone(places);
        ok = jset(jat(jget(wrong, "places"), 0), "needs_you", jnumber(-1)) && !jequal(actual, wrong);
        jfree(wrong);
    }
    jfree(actual);
    jfree(request);
    return ok;
}

static void check_filed_merge(void) {
    /* The second manager's step has no local parent. Both places survive despite the shared slug. */
    const char *input = "{\"managers\":[{\"manager\":\"one\",\"rows\":["
        "{\"id\":\"p\",\"section\":\"working\",\"closed\":false,\"quiet\":false,\"project\":\"p\"},"
        "{\"id\":\"s\",\"part_of\":\"p\",\"section\":\"needs_you\",\"closed\":false,\"quiet\":false},"
        "{\"id\":\"todo_od_s\",\"part_of\":\"p\",\"section\":\"needs_you\",\"closed\":false,\"quiet\":false,\"project\":\"p\"}]},"
        "{\"manager\":\"two\",\"rows\":[{\"id\":\"s\",\"part_of\":\"p\",\"section\":\"needs_you\",\"closed\":false,\"quiet\":false,\"project\":\"p\"}]}]}";
    const char *answer = "{\"counts\":{\"open\":3,\"needs_you\":2,\"in_progress\":1,\"sections\":{"
        "\"needs_you\":2,\"can_wait\":0,\"working\":1,\"waiting\":0,\"todo\":0,\"just_finished\":0,\"someday\":0,\"done\":0}},"
        "\"places\":[{\"id\":\"all\",\"kind\":\"all\",\"title\":\"\",\"needs_you\":2},"
        "{\"id\":\"today\",\"kind\":\"today\",\"title\":\"\",\"needs_you\":0},"
        "{\"id\":\"upcoming\",\"kind\":\"upcoming\",\"title\":\"\",\"needs_you\":0},"
        "{\"id\":\"project:p\",\"kind\":\"project\",\"title\":\"p\",\"project\":\"p\",\"manager\":\"one\",\"needs_you\":1},"
        "{\"id\":\"project:p\",\"kind\":\"project\",\"title\":\"p\",\"project\":\"p\",\"manager\":\"two\",\"needs_you\":1}]}";
    JValue *request = json_parse(input, strlen(input)), *expected = json_parse(answer, strlen(answer));
    JValue *actual = project_case(persona_core_project_todo_counts, request);
    if (!actual || !expected || !jequal(actual, expected)) fail("todo-counts", "merge", "manager-local rollup or totals differ");
    jfree(request);
    jfree(expected);
    jfree(actual);

    /* A held parent counts once for its immediate step, in the parent's project only. */
    const char *held = "{\"rows\":[{\"id\":\"c\",\"part_of\":\"p\",\"section\":\"needs_you\",\"closed\":false,\"quiet\":false,\"project\":\"child\"},"
        "{\"id\":\"p\",\"section\":\"needs_you\",\"closed\":false,\"quiet\":false,\"project\":\"parent\","
        "\"reason\":\"can_wait\",\"ask_present\":true,\"for_briefing\":true}]}";
    request = json_parse(held, strlen(held));
    for (int fallback = 0; fallback <= 1; ++fallback) {
        if (fallback) jset(request, "reader", jstring("apple_fallback"));
        actual = project_case(persona_core_project_todo_counts, request);
        const JValue *places = jget(actual, "places"), *project = jat(places, 3);
        long total, all, part;
        if (jcount(places) != 4 || !text_is(jget(project, "project"), "parent") ||
            !jint(jget(jget(actual, "counts"), "needs_you"), &total) || !jint(jget(jat(places, 0), "needs_you"), &all) ||
            !jint(jget(project, "needs_you"), &part) || total != 1 - fallback || all != total || part != total)
            fail("todo-counts", "held parent", "step alert or project differs");
        jfree(actual);
    }
    jfree(request);
}

static int check_preference(const JValue *example) {
    const JValue *input = jget(example, "input"), *want = jget(example, "expected"), *pref = jget(input, "preference");
    JValue *one = project_case(persona_core_project_pref_scope, input);
    int drift = 0;
    int ok = one && want && jequal(one, want) && jbool(jget(example, "expected_drift"), &drift);
    jfree(one);
    for (int report = 0; report <= 1 && ok; ++report) {
        JValue *request = jnew(J_OBJECT), *preferences = jnew(J_ARRAY), *expected = jnew(J_OBJECT), *items = jnew(J_ARRAY);
        jpush(preferences, jclone(pref));
        jset(request, "preferences", preferences);
        jset(request, "enabled", jclone(jget(input, "enabled")));
        jset(request, "operation", jstring(report ? "drift" : "resolve_all"));
        if (!report || drift) {
            JValue *item = jclone(want);
            if (report) {
                jset(item, "account_value", jclone(jget(pref, "account_value")));
                jset(item, "device_value", jclone(jget(pref, "device_value")));
            }
            jpush(items, item);
        }
        jset(expected, "items", items);
        JValue *actual = project_case(persona_core_project_pref_scope, request);
        ok = actual && jequal(actual, expected);
        jpush(items, jnew(J_OBJECT));
        if (ok && jequal(actual, expected)) ok = 0;
        jfree(actual);
        jfree(request);
        jfree(expected);
    }
    return ok;
}

static void check_probe(const char *name, const uint8_t *head, size_t length, const char *mime) {
    PersonaCoreBytes result = persona_core_project_file_types(head, length);
    if (mime) {
        JValue *actual = result.data && result.length ? json_parse(result.data, result.length) : NULL;
        if (!text_is(actual, mime) || text_is(actual, "wrong")) fail("file-types", name, "wrong MIME or missing JSON string");
        jfree(actual);
    } else if (result.data || result.length || result.capacity) fail("file-types", name, "expected failure buffer");
    persona_core_bytes_free(result);
}

static void check_counts_scope_types(const char *fixtures, const char *manifest_path) {
    static const struct { const char *domain, *file; size_t count; int (*check)(const JValue *); } suites[] = {
        {"todo-counts", "todo_counts.json", 11, check_filed_row}, {"pref-scope", "cases.json", 9, check_preference},
    };
    JValue *manifest = load_json(manifest_path);
    if (jcount(manifest) != 3) fail("counts-scope-types", "manifest", "expected three suites");
    char path[4096];
    for (size_t s = 0; s < sizeof(suites) / sizeof(*suites); ++s) {
        const char *domain = suites[s].domain;
        snprintf(path, sizeof path, "%s/%s/%s", fixtures, domain, suites[s].file);
        JValue *doc = load_json(path);
        const JValue *cases = jget(doc, "cases"), *names = jget(manifest, domain);
        long version = 0;
        if (!jint(jget(doc, "version"), &version) || version != 1 || !ordered_manifest_matches(cases, names, suites[s].count)) {
            fail(domain, "manifest", "version, case names or order differ");
        } else {
            reject_swapped_names(domain, "manifest", cases, names);
            size_t matched = 0;
            for (size_t i = 0; i < suites[s].count; ++i) {
                if (suites[s].check(jat(cases, i))) ++matched;
                else fail(domain, jstr(jat(names, i)), "complete projection differs or wrong answer not detected");
            }
            printf("c-abi: %s %zu/%zu complete ordered results, swapped names rejected\n", domain, matched, suites[s].count);
        }
        jfree(doc);
    }
    const JValue *files = jget(manifest, "file-types");
    if (jcount(files) != 2 || !text_is(jat(files, 0), "typescript.ts") || !text_is(jat(files, 1), "segment.ts"))
        fail("file-types", "manifest", "file names or order differ");
    for (int i = 0; i < 2; ++i) {
        const char *name = i ? "segment.ts" : "typescript.ts", *mime = i ? "video/mp2t" : "text/typescript";
        snprintf(path, sizeof path, "%s/file-types/%s", fixtures, name);
        size_t length = 0;
        uint8_t *bytes = read_file(path, &length);
        if (!bytes || length < 576) fail("file-types", name, "missing or short fixture");
        else {
            check_probe(name, bytes, length, mime);
            check_probe(name, bytes, 576, mime);
            check_probe(name, bytes, 512, mime);
        }
        free(bytes);
    }
    jfree(manifest);
    const char *const exts[] = {".ts", ".mts", ".cts", ".tsx", ".m2ts", ".TS", "ts", "file.ts"};
    for (size_t i = 0; i < sizeof exts / sizeof(*exts); ++i) {
        JValue *request = jnew(J_OBJECT);
        jset(request, "ext", jstring(exts[i]));
        JValue *actual = project_case(persona_core_project_file_types_ext, request);
        int value = 0;
        if (!jbool(actual, &value) || value != (i < 3)) fail("file-types", exts[i], "wrong extension predicate");
        jfree(actual);
        jfree(request);
    }
    const uint8_t cut[] = {0xf0, 0x90, 0x80}, invalid[] = {0xed, 0xa0};
    check_probe("empty", cut, 0, "text/typescript");
    check_probe("cut", cut, sizeof cut, "text/typescript");
    check_probe("invalid", invalid, sizeof invalid, "");
    check_probe("null", NULL, 0, NULL);
    check_probe("null", NULL, 512, NULL);
    check_probe("size", cut, 65537, NULL);
    check_probe("overflow", cut, SIZE_MAX, NULL);
    check_filed_merge();
    check_display_errors(persona_core_project_todo_counts, "todo-counts");
    check_display_errors(persona_core_project_pref_scope, "pref-scope");
    check_display_errors(persona_core_project_file_types_ext, "file-types-ext");
    expect_empty(persona_core_project_todo_counts, "todo-counts", "injected", "{\"rows\":[],\"counts\":{}}");
    expect_empty(persona_core_project_todo_counts, "todo-counts", "missing section", "{\"rows\":[{\"id\":\"x\"}]}");
    expect_empty(persona_core_project_pref_scope, "pref-scope", "invalid", "{\"preference\":{\"key\":\"future\"}}");
    expect_empty(persona_core_project_file_types_ext, "file-types-ext", "bad extension", "{\"ext\":false}");
}

/* ---------- reply language and automatic avatar seed ---------- */

static uint32_t png_u32(const uint8_t *p) {
    return ((uint32_t)p[0] << 24) | ((uint32_t)p[1] << 16) | ((uint32_t)p[2] << 8) | p[3];
}

/* Only the synthetic PNG layout: RGBA8, one IDAT, filter 0 on every row. Fail on any other encoding. */
static int fixture_rgba(const uint8_t *png, size_t length, uint8_t rgba[1024]) {
    static const uint8_t header[] = {0,0,0,16, 0,0,0,16, 8,6,0,0,0};
    static const char *const kinds[] = {"IHDR", "IDAT", "IEND"};
    if (!png || length < 8 || memcmp(png, "\x89PNG\r\n\x1a\n", 8)) return 0;
    size_t pos = 8;
    uint8_t rows[16 * 65];
    for (size_t i = 0; i < 3; ++i) {
        if (length - pos < 12) return 0;
        uint32_t n = png_u32(png + pos);
        const uint8_t *kind = png + pos + 4, *data = kind + 4;
        if (n > length - pos - 12 || n > 4096 || memcmp(kind, kinds[i], 4) ||
            crc32(0, kind, 4 + n) != png_u32(data + n)) return 0;
        if (i == 0 && (n != sizeof header || memcmp(data, header, sizeof header))) return 0;
        if (i == 1) {
            uLongf size = sizeof rows;
            uLong packed = n;
            if (uncompress2(rows, &size, data, &packed) != Z_OK || size != sizeof rows || packed != n) return 0;
        }
        if (i == 2 && n != 0) return 0;
        pos += n + 12;
    }
    for (size_t y = 0; y < 16; ++y) {
        if (rows[y * 65] != 0) return 0;
        memcpy(rgba + y * 64, rows + y * 65 + 1, 64);
    }
    return pos == length;
}

static JValue *project_avatar(const char *fixtures, const char *file) {
    if (!file || !*file || strpbrk(file, "/\\")) return NULL;
    char path[4096];
    int size = snprintf(path, sizeof(path), "%s/look-colors/%s", fixtures, file);
    if (size < 0 || (size_t)size >= sizeof path) return NULL;
    size_t length = 0;
    uint8_t rgba[1024], *png = read_file(path, &length);
    int ok = fixture_rgba(png, length, rgba);
    free(png);
    if (!ok) return NULL;
    PersonaCoreBytes result = persona_core_project_look_colors(rgba, sizeof rgba);
    JValue *value = result.data && result.length ? json_parse(result.data, result.length) : NULL;
    persona_core_bytes_free(result);
    return value;
}

static void check_reply_and_color(const char *fixtures, const char *manifest_path) {
    JValue *manifest = load_json(manifest_path);
    if (jcount(manifest) != 2) fail("reply-color", "manifest", "expected two suites");
    for (int colors = 0; colors <= 1; ++colors) {
        const char *domain = colors ? "look-colors" : "reply-language";
        size_t count = colors ? 5 : 22;
        char path[4096];
        snprintf(path, sizeof path, "%s/%s/cases.json", fixtures, domain);
        JValue *doc = load_json(path);
        const JValue *cases = jget(doc, "cases"), *names = jget(manifest, domain);
        long version = 0;
        if (!jint(jget(doc, "version"), &version) || version != 1 || !ordered_manifest_matches(cases, names, count)) {
            fail(domain, "manifest", "version, case names or order differ");
            jfree(doc);
            continue;
        }
        reject_swapped_names(domain, "manifest", cases, names);
        size_t matched = 0;
        for (size_t i = 0; i < count; ++i) {
            const JValue *row = jat(cases, i), *expected = jget(row, colors ? "expected_seed" : "expected");
            const char *name = jstr(jat(names, i));
            JValue *actual = colors ? project_avatar(fixtures, jstr(jget(row, "file")))
                                    : project_case(persona_core_project_reply_language, jget(row, "input"));
            if (!expected || !actual || !jequal(actual, expected)) {
                fail(domain, name, "complete projection differs or PNG decode failed");
            } else {
                ++matched;
                JValue *wrong = colors ? jstring("#000000") : jclone(expected);
                if (!colors) jset(wrong, "lang", jstring("wrong"));
                if (!wrong || jequal(actual, wrong)) fail(domain, name, "wrong result not detected");
                jfree(wrong);
            }
            jfree(actual);
        }
        printf("c-abi: %s %zu/%zu complete ordered results, swapped names rejected\n", domain, matched, count);
        jfree(doc);
    }
    jfree(manifest);
    check_display_errors(persona_core_project_reply_language, "reply-language");
    expect_empty(persona_core_project_reply_language, "reply-language", "size", "{\"text\":\"\",\"full_size\":-1}");
    expect_empty(persona_core_project_reply_language, "reply-language", "duplicate", "{\"text\":\"\",\"text\":\"\"}");
    expect_empty(persona_core_project_reply_language, "reply-language", "injected", "{\"text\":\"\",\"expected\":{}}");
    const uint8_t pixel[] = {0, 0, 0, 0};
    const size_t rejected[] = {0, 1, 2, 3, 4 * 1024 * 1024 + 4, SIZE_MAX};
    for (size_t i = 0; i < sizeof rejected / sizeof(*rejected); ++i) {
        PersonaCoreBytes result = persona_core_project_look_colors(pixel, rejected[i]);
        if (result.data || result.length || result.capacity) fail("look-colors", "length", "invalid size accepted");
        persona_core_bytes_free(result);
    }
    PersonaCoreBytes empty = persona_core_project_look_colors(NULL, 4);
    if (empty.data || empty.length || empty.capacity) fail("look-colors", "null", "null accepted");
    persona_core_bytes_free(empty);
}

/* ---------- sidebar and usage replays ---------- */

static JValue *sidebar_usage_fixture(const char *fixtures, const char *file) {
    char path[4096];
    snprintf(path, sizeof(path), "%s/%s", fixtures, file);
    return load_json(path);
}

static void expect_projection(Projection project, const char *domain, const char *name,
                              const JValue *input, const JValue *expected) {
    JValue *actual = project_case(project, input);
    if (!actual || !expected || !jequal(actual, expected)) fail(domain, name, "complete JSON result differs");
    jfree(actual);
}

/* The alias and product fixtures are objects, not arrays of named cases. Pin the exact
 * key sequence independently and reject a swapped manifest even if both values agree. */
static int object_manifest_matches(const JValue *object, const JValue *names, size_t count) {
    if (!object || object->kind != J_OBJECT || jcount(object) != count || !names ||
        names->kind != J_ARRAY || jcount(names) != count) return 0;
    for (size_t i = 0; i < count; ++i) {
        const char *name = jstr(jat(names, i));
        if (!name || !*name || strcmp(object->u.object.members[i].key, name)) return 0;
        for (size_t j = 0; j < i; ++j) if (jequal(jat(names, i), jat(names, j))) return 0;
    }
    return 1;
}

static void check_navigation(const char *fixtures, const JValue *manifest) {
    const char *domain = "navigation";
    JValue *doc = sidebar_usage_fixture(fixtures, "navigation/sidebar-default-hidden.json");
    const JValue *cases = jget(doc, "cases"), *names = jget(manifest, domain), *sections = jget(manifest, "sections");
    const char *capability = jstr(jget(doc, "capability"));
    long version = 0;
    if (!jint(jget(doc, "version"), &version) || version != 1 || !capability ||
        strcmp(capability, "navigation_sidebar_visibility_v2") || !ordered_manifest_matches(cases, names, 5) ||
        !sections || sections->kind != J_ARRAY || jcount(sections) != 5) {
        fail(domain, "manifest", "version, capability, case names, order or sections differ");
    } else {
        reject_swapped_names(domain, "manifest", cases, names);
        for (size_t i = 0; i < 5; ++i) {
            const JValue *row = jat(cases, i);
            JValue *expected = jclone(jget(row, "expected"));
            if (!jset(expected, "sections", jclone(jat(sections, i)))) fail(domain, "sections", "missing sections");
            expect_projection(persona_core_project_navigation, domain, jstr(jat(names, i)), jget(row, "input"), expected);
            jfree(expected);
        }
    }
    jfree(doc);
    doc = sidebar_usage_fixture(fixtures, "navigation/sidebar-page-aliases.json");
    const JValue *aliases = jget(manifest, "aliases"), *web = jget(doc, "web"), *legacy = jget(doc, "harmonyAliases");
    if (!object_manifest_matches(doc, aliases, 2) || !web || web->kind != J_OBJECT ||
        !legacy || legacy->kind != J_OBJECT || jcount(legacy) != 4) {
        fail(domain, "aliases", "expected both saved spellings and all alias fields");
    } else {
        JValue *request = jnew(J_OBJECT);
        if (!jset(request, "pages", jclone(web))) {
            fail(domain, "aliases", "cannot build request");
            jfree(request);
            jfree(doc);
            return;
        }
        JValue *pages = jget(request, "pages");
        expect_projection(persona_core_project_navigation, domain, "web", request, web);
        for (size_t i = 0; i < jcount(legacy); ++i) {
            JMember field = legacy->u.object.members[i];
            if (!jset(pages, field.key, jclone(field.value))) fail(domain, "aliases", "cannot overlay alias");
        }
        if (jequal(pages, web)) fail(domain, "aliases", "no legacy spelling exercised");
        expect_projection(persona_core_project_navigation, domain, "harmonyAliases", request, web);
        jfree(request);
    }
    jfree(doc);
    check_display_errors(persona_core_project_navigation, domain);
    expect_empty(persona_core_project_navigation, domain, "duplicate_assignment", "{\"pages\":{\"assign\":{\"kb\":\"a\",\"kb\":\"b\"}}}");
    expect_empty(persona_core_project_navigation, domain, "duplicate_extra", "{\"pages\":{\"future\":1,\"future\":2}}");
    expect_empty(persona_core_project_navigation, domain, "wrong_list", "{\"pages\":{\"shown\":true}}");
    expect_empty(persona_core_project_navigation, domain, "injected", "{\"catalog\":[],\"record\":{},\"shown\":[]}");
}

static void check_usage_windows(const char *fixtures, const JValue *manifest) {
    const char *domain = "usage_windows";
    JValue *doc = sidebar_usage_fixture(fixtures, "usage-windows/visibility.json");
    const JValue *accounts = jget(doc, "accounts"), *rows = jget(manifest, domain);
    if (!jstr(jget(doc, "now")) || !accounts || accounts->kind != J_ARRAY || jcount(accounts) != 4 ||
        !rows || rows->kind != J_ARRAY || jcount(rows) != 4 || jcount(jget(doc, "visible")) != 2) {
        fail(domain, "manifest", "missing accounts, policy rows or visible IDs");
    } else {
        JValue *request = jnew(J_OBJECT), *expected = jnew(J_OBJECT);
        jset(request, "now", jclone(jget(doc, "now")));
        jset(request, "accounts", jclone(accounts));
        jset(expected, "visible", jclone(jget(doc, "visible")));
        jset(expected, "rows", jclone(rows));
        expect_projection(persona_core_project_usage_windows, domain, "filter", request, expected);
        JValue *wrong = jclone(expected);
        JValue *actual = project_case(persona_core_project_usage_windows, request);
        if (!actual || !jset(wrong, "visible", jnew(J_ARRAY)) || jequal(actual, wrong))
            fail(domain, "filter", "wrong visibility not detected");
        jfree(wrong);
        wrong = jclone(expected);
        if (!actual || !jset(jat(jget(wrong, "rows"), 0), "stale", jbool_value(1)) || jequal(actual, wrong))
            fail(domain, "filter", "wrong stale flag not detected");
        jfree(wrong);
        jfree(actual);
        jfree(request);
        jfree(expected);
        for (size_t i = 0; i < 4; ++i) {
            const JValue *account = jat(accounts, i), *row = jat(rows, i);
            const char *id = jstr(jget(account, "id"));
            if (!id || !jstr(jget(row, "id")) || strcmp(id, jstr(jget(row, "id")))) {
                fail(domain, "manifest", "wrong account order");
                continue;
            }
            request = jnew(J_OBJECT);
            jset(request, "now", jclone(jget(doc, "now")));
            jset(request, "account", jclone(account));
            expect_projection(persona_core_project_usage_windows, domain, id, request, jget(row, "stale"));
            jfree(request);
        }
    }
    jfree(doc);
    check_display_errors(persona_core_project_usage_windows, domain);
    expect_empty(persona_core_project_usage_windows, domain, "missing_now", "{\"account\":{}}");
    expect_empty(persona_core_project_usage_windows, domain, "bad_now", "{\"now\":\"invalid\",\"accounts\":[]}");
}

static void check_agent_names(const char *fixtures, const JValue *manifest) {
    const char *domain = "agent_names";
    JValue *doc = sidebar_usage_fixture(fixtures, "agent-names/names.json");
    const JValue *names = jget(doc, "names"), *kinds = jget(manifest, domain);
    long version = 0;
    if (!jint(jget(doc, "version"), &version) || version != 1 || !object_manifest_matches(names, kinds, 10)) {
        fail(domain, "manifest", "version, agent kinds or order differ");
    } else {
        JValue *batch = jnew(J_OBJECT), *expected = jnew(J_ARRAY);
        jset(batch, "kinds", jclone(kinds));
        for (size_t i = 0; i < 10; ++i) {
            const char *kind = jstr(jat(kinds, i));
            JValue *single = jnew(J_OBJECT);
            jset(single, "kind", jstring(kind));
            expect_projection(persona_core_project_agent_names, domain, kind, single, jget(names, kind));
            jpush(expected, jclone(jget(names, kind)));
            jfree(single);
        }
        static const char *const readers[] = {"session", "apple_usage", "android_usage"};
        for (size_t i = 0; i < 3; ++i) {
            jset(batch, "reader", jstring(readers[i]));
            expect_projection(persona_core_project_agent_names, domain, readers[i], batch, expected);
        }
        if (jcount(expected) == 10) {
            JValue *first = jat(expected, 0);
            expected->u.array.items[0] = jat(expected, 1);
            expected->u.array.items[1] = first;
            JValue *actual = project_case(persona_core_project_agent_names, batch);
            if (!actual || jequal(actual, expected)) fail(domain, "batch", "wrong product order not detected");
            jfree(actual);
        } else fail(domain, "batch", "incomplete product list");
        jfree(batch);
        jfree(expected);
    }
    jfree(doc);
    check_display_errors(persona_core_project_agent_names, domain);
    expect_empty(persona_core_project_agent_names, domain, "wrong_type", "{\"kinds\":[false]}");
    expect_empty(persona_core_project_agent_names, domain, "ambiguous", "{\"kind\":\"x\",\"kinds\":[]}");
}

static void check_sidebar_usage(const char *fixtures, const char *path) {
    int before = failures;
    JValue *manifest = load_json(path);
    if (jcount(manifest) != 5) fail("sidebar-usage", "manifest", "missing or extra sections");
    check_navigation(fixtures, manifest);
    check_usage_windows(fixtures, manifest);
    check_agent_names(fixtures, manifest);
    jfree(manifest);
    if (failures == before) puts("c-abi: navigation 5/5 + 2 aliases, usage 4/4 + filter, agent names 10/10 + 3 batches; swapped order rejected");
}

static void check_deep_links(const char *fixtures, const char *manifest_path) {
    static const struct { const char *op; size_t count; } suites[] = {{"build", 28}, {"links", 4}, {"parse", 78}};
    const char *domain = "deep-links";
    char path[4096];
    snprintf(path, sizeof(path), "%s/deep-links/cases.json", fixtures);
    JValue *doc = load_json(path), *manifest = load_json(manifest_path);
    const JValue *profiles = jget(doc, "hubs");
    long version = 0;
    size_t total = 0, routes = 0;
    if (!jint(jget(doc, "version"), &version) || version != 1 || !profiles || profiles->kind != J_OBJECT ||
        jcount(manifest) != sizeof(suites) / sizeof(*suites)) {
        fail(domain, "manifest", "missing profiles, wrong version or suite count");
        goto done;
    }
    for (size_t s = 0; s < sizeof(suites) / sizeof(*suites); ++s) {
        const char *op = suites[s].op;
        const JValue *cases = jget(doc, op), *names = jget(manifest, op);
        if (!ordered_manifest_matches(cases, names, suites[s].count)) {
            fail(domain, op, "case name, order or count differs");
            continue;
        }
        reject_swapped_names(domain, op, cases, names);
        size_t matched = 0;
        for (size_t i = 0; i < suites[s].count; ++i) {
            const JValue *c = jat(cases, i);
            const char *name = jstr(jget(c, "name"));
            JValue *request = jnew(J_OBJECT), *expected = jnew(J_OBJECT);
            jset(request, "operation", jstring(op));
            if (!strcmp(op, "parse")) {
                const JValue *aliases = jget(c, "hubs");
                JValue *hubs = jnew(J_ARRAY);
                for (size_t h = 0; h < jcount(aliases); ++h) {
                    const char *key = jstr(jat(aliases, h));
                    if (key) jpush(hubs, jclone(jget(profiles, key)));
                }
                if (!aliases || aliases->kind != J_ARRAY || jcount(hubs) != jcount(aliases))
                    fail(domain, name, "unknown paired profile");
                jset(request, "url", jclone(jget(c, "url")));
                jset(request, "hubs", hubs);
                jset(expected, "page", jclone(jget(c, "page")));
                if (jget(c, "reason")) jset(expected, "reason", jclone(jget(c, "reason")));
            } else {
                jset(request, "page", jclone(jget(c, "page")));
                if (!strcmp(op, "build")) {
                    jset(expected, "path", jclone(jget(c, "path")));
                } else {
                    jset(request, "base", jclone(jget(c, "base")));
                    jset(expected, "web", jclone(jget(c, "web")));
                    jset(expected, "app", jclone(jget(c, "app")));
                }
            }
            JValue *actual = project_case(persona_core_project_deep_links, request);
            int ok = actual && expected && jequal(actual, expected);
            if (!ok) fail(domain, name, "complete result differs");
            JValue *wrong = jclone(expected);
            const char *field = !strcmp(op, "parse") ? "page" : (!strcmp(op, "links") ? "web" : "path");
            if (ok && (!jset(wrong, field, jstring("wrong")) || jequal(actual, wrong)))
                fail(domain, name, "wrong value not detected");
            jfree(wrong);
            jfree(actual);
            if (jget(c, "route") || jget(c, "reason")) {
                jset(request, "desktop", jbool_value(1));
                if (jget(c, "route")) {
                    jset(expected, "route", jclone(jget(c, "route")));
                    ++routes;
                }
                actual = project_case(persona_core_project_deep_links, request);
                if (!actual || !jequal(actual, expected)) {
                    fail(domain, name, "desktop route or refusal differs");
                    ok = 0;
                }
                jfree(actual);
            }
            if (ok) ++matched;
            jfree(request);
            jfree(expected);
        }
        total += matched;
        printf("c-abi: deep-links/%s %zu/%zu complete results; swapped manifest rejected\n", op, matched, suites[s].count);
    }
    if (total != 110 || routes != 14) fail(domain, "manifest", "expected 110 results and 14 pinned routes");
    expect_empty(persona_core_project_deep_links, domain, "invalid_utf8", "\xff");
    expect_empty(persona_core_project_deep_links, domain, "invalid_json", "not JSON");
    expect_empty(persona_core_project_deep_links, domain, "missing_fields", "{}");
    expect_empty(persona_core_project_deep_links, domain, "positional", "[\"build\",{\"page\":\"persona\"}]");
    expect_empty(persona_core_project_deep_links, domain, "missing_id", "{\"operation\":\"build\",\"page\":{\"page\":\"todo\"}}");
    expect_empty(persona_core_project_deep_links, domain, "injected_result",
                 "{\"operation\":\"parse\",\"hubs\":[],\"url\":\"x\",\"page\":null}");
done:
    jfree(manifest);
    jfree(doc);
}

/* ---------- side-session placement, root states and card destinations ---------- */

static void check_side_fold(const char *fixtures, const char *manifest_path) {
    const char *domain = "side-fold";
    char path[4096];
    snprintf(path, sizeof(path), "%s/side-fold/cases.json", fixtures);
    JValue *doc = load_json(path), *cases = jget(doc, "cases"), *names = load_json(manifest_path);
    long version = -1;
    if (!jint(jget(doc, "version"), &version) || version != 1 || jcount(cases) != 15 || jcount(names) != 15) {
        fail(domain, "manifest", "version or count differs");
        jfree(doc);
        jfree(names);
        return;
    }
    const char *seen[15];
    size_t count = 0, matched = 0;
    for (size_t i = 0; i < 15; i++) {
        JValue *c = jat(cases, i);
        const char *name = jstr(jget(c, "name")), *pinned = jstr(jat(names, i));
        if (!name || !*name || !pinned || strcmp(name, pinned) || manifest_has(seen, count, name)) {
            fail(domain, "manifest", "case name, uniqueness or order differs");
            continue;
        }
        seen[count++] = name;
        JValue *actual = project_case(persona_core_project_side_fold, jget(c, "input"));
        JValue *expected = jget(c, "expected");
        if (!actual || !expected || !jequal(actual, expected)) {
            fail(domain, name, "fold, rows or cards differ");
        } else {
            matched++;
            JValue *wrong = jclone(expected);
            if (!jset(jat(jget(wrong, "rows"), 0), "state", jstring("wrong")) || jequal(actual, wrong)) {
                fail(domain, name, "wrong row state not detected");
            }
            jfree(wrong);
        }
        jfree(actual);
    }
    if (matched != 15) fail(domain, "cases", "incomplete replay");
    printf("c-abi: side-fold/cases.json %zu/15 results\n", matched);
    jfree(names);
    jfree(doc);
    expect_empty(persona_core_project_side_fold, domain, "invalid_utf8", "\xff");
    expect_empty(persona_core_project_side_fold, domain, "invalid_json", "not JSON");
    expect_empty(persona_core_project_side_fold, domain, "missing_input", "{}");
    expect_empty(persona_core_project_side_fold, domain, "positional_array", "[[],[],false]");
}

/* ---------- one settled background round: only the items cross the ABI ---------- */

static void check_background_fold(const char *fixtures, const char *manifest_path) {
    const char *domain = "background_fold";
    char path[4096];
    snprintf(path, sizeof(path), "%s/background-fold/cases.json", fixtures);
    JValue *doc = load_json(path), *manifest = load_json(manifest_path);
    const JValue *cases = jget(doc, "cases"), *names = jget(manifest, "names");
    const JValue *extra = jget(manifest, "additional_settled_locks");
    long version = 0;
    size_t matched = 0, added = 0;
    if (!jint(jget(doc, "version"), &version) || version != 1 || !cases || cases->kind != J_ARRAY ||
        jcount(cases) != 20 || !names || names->kind != J_ARRAY || jcount(names) != 20 ||
        !extra || extra->kind != J_OBJECT || jcount(extra) != 2) {
        fail(domain, "manifest", "expected version 1, 20 ordered names and two additional lock reasons");
        goto done;
    }
    for (size_t i = 0; i < 20; ++i) {
        const JValue *c = jat(cases, i);
        const char *name = jstr(jget(c, "name"));
        int folds;
        if (!name || !*name || !jequal(jget(c, "name"), jat(names, i)) || !jbool(jget(c, "folds"), &folds)) {
            fail(domain, "manifest", "case name, order or fold flag differs");
            continue;
        }
        for (size_t j = 0; j < i; ++j) {
            if (jequal(jat(names, i), jat(names, j))) fail(domain, name, "duplicate case");
        }
        const JValue *lock = jget(c, "lock"), *marked = jget(c, "marked");
        if (jget(extra, name)) {
            if (lock || folds) fail(domain, name, "cannot override a fixture verdict");
            else { lock = jget(extra, name); ++added; }
        }
        JValue *input = jnew(J_OBJECT), *expected = jnew(J_OBJECT);
        if (!jset(input, "items", jclone(jget(c, "items"))) || !jset(expected, "folds", jbool_value(folds)) ||
            (lock && !jset(expected, "lock", jclone(lock))) || (marked && !jset(expected, "marked", jclone(marked)))) {
            fail(domain, name, "cannot build request or expectation");
        } else {
            JValue *actual = project_case(persona_core_project_background_fold, input);
            if (!actual || !jequal(actual, expected)) fail(domain, name, "fold, settled lock or marked item differs");
            else ++matched;
            if (!jset(expected, "folds", jbool_value(!folds)) || (actual && jequal(actual, expected)))
                fail(domain, name, "inverted fold flag not detected");
            jfree(actual);
        }
        jfree(expected);
        jfree(input);
    }
    expect_empty(persona_core_project_background_fold, domain, "invalid_utf8", "\xff");
    expect_empty(persona_core_project_background_fold, domain, "invalid_json", "not JSON");
    expect_empty(persona_core_project_background_fold, domain, "missing_round", "{}");
    expect_empty(persona_core_project_background_fold, domain, "empty_round", "{\"items\":[]}");
    expect_empty(persona_core_project_background_fold, domain, "bad_row", "{\"items\":[[]]}");
done:
    if (matched != 20 || added != 2) fail(domain, "cases.json", "incomplete replay");
    printf("c-abi: background-fold/cases.json %zu/20 fold, lock and mark\n", matched);
    jfree(manifest);
    jfree(doc);
}

/* ---------- session search: one shared inventory and clock, one query at a time ---------- */

static void check_search_web_compat(const char *fixtures) {
    static const char *const names[] = {"legacy_offline_errors", "herdr_display_titles"};
    char path[4096];
    snprintf(path, sizeof(path), "%s/session-search/web-compat.json", fixtures);
    JValue *doc = load_json(path);
    const JValue *cases = jget(doc, "cases");
    size_t count = sizeof(names) / sizeof(names[0]);
    if (jcount(cases) != count) fail("session-search", "web-compat.json", "wrong case count");
    for (size_t i = 0; i < count; ++i) {
        const JValue *c = jat(cases, i);
        const char *name = jstr(jget(c, "name"));
        const JValue *expected = jget(c, "expected");
        JValue *actual = project_case(persona_core_project_session_search, jget(c, "input"));
        if (!name || strcmp(name, names[i]) || !actual || !expected || expected->kind != J_ARRAY ||
            !jequal(actual, expected)) {
            fail("session-search", names[i], "Web case name or ordered hits differ");
        }
        jfree(actual);
    }
    jfree(doc);
}

static void check_session_search(const char *fixtures, const char *manifest_path) {
    const char *domain = "session-search";
    char path[4096];
    snprintf(path, sizeof(path), "%s/session-search/cases.json", fixtures);
    JValue *doc = load_json(path);
    JValue *cases = jget(doc, "cases");
    JValue *names = load_json(manifest_path);
    JValue *input = jnew(J_OBJECT);
    static const char *const fields[] = {"now", "machines", "pins", "interactions", "sessions"};
    size_t matched = 0;
    if (!cases || cases->kind != J_ARRAY || !names || names->kind != J_ARRAY ||
        jcount(cases) != 32 || jcount(names) != 32) {
        fail(domain, "manifest", "expected exactly 32 queries and names");
        goto done;
    }
    for (size_t i = 0; i < sizeof(fields) / sizeof(fields[0]); ++i) {
        if (!jset(input, fields[i], jclone(jget(doc, fields[i])))) {
            fail(domain, fields[i], "missing snapshot field");
            goto done;
        }
    }
    for (size_t i = 0; i < 32; ++i) {
        const JValue *c = jat(cases, i);
        const char *name = jstr(jget(c, "name"));
        const JValue *query = jget(jget(c, "input"), "query");
        if (!name || !*name || !jstr(jat(names, i)) || !jequal(jget(c, "name"), jat(names, i))) {
            fail(domain, "manifest", "case name or order differs");
            continue;
        }
        for (size_t j = 0; j < i; ++j) {
            if (jstr(jat(names, j)) && jequal(jat(names, i), jat(names, j))) fail(domain, name, "duplicate case");
        }
        if (!jstr(query) || !jstr(jget(c, "query")) || !jequal(query, jget(c, "query")) ||
            !jset(input, "query", jclone(query))) {
            fail(domain, name, "missing or inconsistent query");
            continue;
        }
        JValue *actual = project_case(persona_core_project_session_search, input);
        const JValue *expected = jget(c, "expected");
        if (!actual || !expected || expected->kind != J_ARRAY || !jequal(actual, expected)) {
            fail(domain, name, "complete ordered hits differ");
        } else {
            ++matched;
            JValue *wrong = jclone(expected);
            if (jcount(expected)) {
                if (!jset(jat(wrong, 0), "score", jnumber(-1))) fail(domain, name, "cannot mutate score");
            } else {
                jpush(wrong, jnew(J_OBJECT));
            }
            if (!wrong || jequal(actual, wrong)) fail(domain, name, "wrong result not detected");
            jfree(wrong);
        }
        jfree(actual);
    }
    expect_empty(persona_core_project_session_search, domain, "invalid_utf8", "\xff");
    expect_empty(persona_core_project_session_search, domain, "invalid_json", "not JSON");
    expect_empty(persona_core_project_session_search, domain, "missing_fields", "{}");
    expect_empty(persona_core_project_session_search, domain, "positional_array",
        "[\"q\",\"2026-01-01T00:00:00Z\",[],{\"sessions\":[]},[],[]]");
    expect_empty(persona_core_project_session_search, domain, "invalid_time",
        "{\"now\":\"bad\",\"query\":\"q\",\"machines\":[],\"pins\":{\"sessions\":[]},\"interactions\":[],\"sessions\":[]}");
done:
    if (matched != 32) fail(domain, "cases.json", "incomplete replay");
    printf("c-abi: session-search/cases.json %zu/32 complete ordered results\n", matched);
    jfree(input);
    jfree(names);
    jfree(doc);
}

/* ---------- chat search: only the hub item goes into the library ---------- */

static void check_chat_search(const char *fixtures, const char *manifest_path) {
    const char *domain = "chat-search";
    char path[4096];
    snprintf(path, sizeof(path), "%s/chat-search/cases.json", fixtures);
    JValue *doc = load_json(path);
    JValue *cases = jget(doc, "cases");
    JValue *names = load_json(manifest_path);
    size_t matched = 0;
    long version;
    if (!jint(jget(doc, "version"), &version) || version != 1 || !cases || cases->kind != J_ARRAY ||
        !names || names->kind != J_ARRAY || jcount(cases) != 20 || jcount(names) != 20) {
        fail(domain, "manifest", "expected version 1 and exactly 20 items and names");
        goto done;
    }
    for (size_t i = 0; i < 20; ++i) {
        const JValue *c = jat(cases, i);
        const char *name = jstr(jget(c, "name"));
        if (!name || !*name || !jequal(jget(c, "name"), jat(names, i))) {
            fail(domain, "manifest", "case name or order differs");
            continue;
        }
        for (size_t j = 0; j < i; ++j) {
            if (jequal(jat(names, i), jat(names, j))) fail(domain, name, "duplicate name");
        }
        JValue *expected = jnew(J_OBJECT);
        JValue *actual = project_case(persona_core_project_chat_search, jget(c, "item"));
        if (!jset(expected, "fields", jclone(jget(c, "fields"))) || !jset(expected, "index", jclone(jget(c, "index"))) ||
            !actual || !jequal(actual, expected)) {
            fail(domain, name, "complete ordered fields or nullable index differ");
        } else {
            ++matched;
            if (!jset(expected, "index", jstring("wrong index")) || jequal(actual, expected))
                fail(domain, name, "wrong index not detected");
            if (!jset(expected, "index", jclone(jget(c, "index"))) || !jset(expected, "fields", jnew(J_ARRAY)) ||
                jequal(actual, expected)) fail(domain, name, "missing fields not detected");
        }
        jfree(actual);
        jfree(expected);
    }
    const char ordered[] = "{\"id\":\"m\",\"seq\":1,\"kind\":\"tool_use\",\"role\":\"assistant\","
        "\"tool_input\":{\"z\":\"first\",\"a\":[false,\"last\"]}}";
    const char wanted[] = "{\"fields\":[[\"tool_input\",\"first\\nlast\"]],\"index\":null}";
    JValue *tool = json_parse(ordered, sizeof(ordered) - 1);
    JValue *output = project_case(persona_core_project_chat_search, tool);
    JValue *want = json_parse(wanted, sizeof(wanted) - 1);
    if (!output || !want || !jequal(output, want)) fail(domain, "tool_input", "wire order lost");
    jfree(tool);
    jfree(output);
    jfree(want);
    const char prompt[] = "{\"id\":\"m\",\"seq\":2,\"kind\":\"text\",\"role\":\"user\","
        "\"text\":\"<persona-answer-again />\\nask again\"}";
    const char no_words[] = "{\"fields\":[],\"index\":null}";
    JValue *old = json_parse(prompt, sizeof(prompt) - 1);
    output = project_case(persona_core_project_chat_search, old);
    want = json_parse(no_words, sizeof(no_words) - 1);
    if (!output || !want || !jequal(output, want)) fail(domain, "injected", "unmarked model prompt leaked");
    jfree(old);
    jfree(output);
    jfree(want);
    expect_empty(persona_core_project_chat_search, domain, "invalid_utf8", "\xff");
    expect_empty(persona_core_project_chat_search, domain, "invalid_json", "not JSON");
    expect_empty(persona_core_project_chat_search, domain, "missing_fields", "{}");
    expect_empty(persona_core_project_chat_search, domain, "invalid_injected",
        "{\"id\":\"m\",\"seq\":1,\"kind\":\"text\",\"role\":\"user\",\"injected\":[\"system\",\"line\",null]}");
done:
    if (matched != 20) fail(domain, "cases.json", "incomplete replay");
    printf("c-abi: chat-search/cases.json %zu/20 ordered fields and nullable index\n", matched);
    jfree(names);
    jfree(doc);
}

/* ---------- Inbox: keep the caller's five headings separate from the original case inputs ---------- */

static void check_inbox(const char *fixtures, const char *manifest_path) {
    static const struct { const char *file; size_t count; } suites[] = {
        {"item_state.json", 2}, {"hub_order.json", 3}, {"sections.json", 6}, {"filters.json", 9},
        {"agents.json", 6}, {"ties.json", 2}, {"status.json", 3}, {"bar.json", 23},
        {"bar_landing.json", 7}, {"bar_search.json", 4},
    };
    const char *domain = "inbox";
    JValue *manifest = load_json(manifest_path);
    const JValue *files = jget(manifest, "files"), *titles = jget(manifest, "section_titles");
    if (jcount(files) != sizeof(suites) / sizeof(suites[0]) || jcount(titles) != 5) {
        fail(domain, "manifest", "missing or unexpected suite set or headings");
        jfree(manifest);
        return;
    }
    size_t total = 0;
    for (size_t f = 0; f < sizeof(suites) / sizeof(suites[0]); ++f) {
        char path[4096];
        const char *file = suites[f].file;
        snprintf(path, sizeof(path), "%s/inbox/%s", fixtures, file);
        JValue *doc = load_json(path);
        const JValue *suite = jget(files, file), *names = jget(suite, "cases");
        const JValue *cases = jget(doc, "cases"), *op = jget(doc, "operation");
        long version = 0;
        if (!jint(jget(doc, "schema_version"), &version) || version != 1 || !jstr(op) ||
            !jstr(jget(suite, "operation")) || !jequal(op, jget(suite, "operation")) ||
            !names || names->kind != J_ARRAY || jcount(names) != suites[f].count ||
            !cases || cases->kind != J_ARRAY || jcount(cases) != suites[f].count) {
            fail(domain, file, "schema, operation or count differs");
            jfree(doc);
            continue;
        }
        size_t matched = 0;
        for (size_t i = 0; i < suites[f].count; ++i) {
            const JValue *c = jat(cases, i), *expected = jget(c, "expected");
            const char *name = jstr(jget(c, "name"));
            if (!name || !*name || !jequal(jget(c, "name"), jat(names, i))) {
                fail(domain, file, "case name or order differs");
                continue;
            }
            for (size_t j = 0; j < i; ++j) {
                if (jequal(jat(names, i), jat(names, j))) fail(domain, name, "duplicate case within file");
            }
            JValue *request = jnew(J_OBJECT);
            if (!jset(request, "operation", jclone(op)) || !jset(request, "input", jclone(jget(c, "input"))) ||
                (!strcmp(jstr(op), "inbox_list") && !jset(request, "section_titles", jclone(titles)))) {
                fail(domain, name, "could not build request");
                jfree(request);
                continue;
            }
            JValue *actual = project_case(persona_core_project_inbox, request);
            jfree(request);
            if (!actual || !expected || expected->kind != J_OBJECT || !jcount(expected) || !jequal(actual, expected)) {
                fail(domain, name, "complete expected object differs");
            } else {
                ++matched;
                JValue *wrong = jclone(expected);
                if (!jset(wrong, expected->u.object.members[0].key, jnumber(-1)) || jequal(actual, wrong)) {
                    fail(domain, name, "wrong field not detected");
                }
                jfree(wrong);
            }
            jfree(actual);
        }
        printf("c-abi: inbox/%s %zu/%zu complete results\n", file, matched, suites[f].count);
        total += matched;
        jfree(doc);
    }
    jfree(manifest);
    if (total != 65) fail(domain, "manifest", "expected 65 complete results");
    expect_empty(persona_core_project_inbox, domain, "invalid_utf8", "\xff");
    expect_empty(persona_core_project_inbox, domain, "invalid_json", "not JSON");
    expect_empty(persona_core_project_inbox, domain, "missing_fields", "{}");
    expect_empty(persona_core_project_inbox, domain, "positional_array", "[\"hub_inbox_order\",{\"items\":[]}]");
    expect_empty(persona_core_project_inbox, domain, "invalid_time",
        "{\"operation\":\"hub_inbox_order\",\"input\":{\"items\":[{\"id\":\"i\",\"account\":\"a\",\"kind\":\"dm\","
        "\"title\":\"\",\"preview\":\"\",\"updated_at\":\"bad\"}]}}");
}

/* ---------- recents: the same original JSON documents as the ArkTS host replay ---------- */

static void check_recents(const char *fixtures) {
    static const char *const domains[] = {"recent_conversations", "recent_setups"};
    static const char *const conversation_names[] = {
        "open_into_empty", "open_goes_first", "open_again_moves_to_front", "open_the_first_again", "keeps_ten",
        "ignores_empty", "shown_skips_the_current", "shown_skips_the_missing", "shown_up_to_the_limit",
        "shown_without_a_current", "shown_nothing_else",
    };
    static const char *const setup_names[] = {
        "record_into_empty", "record_moves_the_same_setup_first", "record_keeps_twenty", "record_differs_by_model",
        "cards_skip_unknown_machines", "cards_at_most_three", "cards_offline_shown",
        "model_of_the_latest_same_launcher", "model_other_launcher_is_default", "model_unknown_machine",
    };
    static const char *const *names[] = {conversation_names, setup_names};
    static const size_t counts[] = {
        sizeof(conversation_names) / sizeof(conversation_names[0]),
        sizeof(setup_names) / sizeof(setup_names[0]),
    };
    size_t replayed = 0;
    for (size_t domain = 0; domain < 2; domain++) {
        char path[4096];
        snprintf(path, sizeof(path), "%s/recents/%s.json", fixtures, domains[domain]);
        JValue *doc = load_json(path);
        JValue *cases = jget(doc, "cases");
        long schema = -1;
        if (!jint(jget(doc, "schema_version"), &schema) || schema != 1) {
            fail("recents", domains[domain], "schema version differs");
        }
        if (jcount(cases) != counts[domain]) fail("recents", domains[domain], "case count differs");
        for (size_t i = 0; i < counts[domain]; i++) {
            JValue *c = jat(cases, i);
            const char *name = jstr(jget(c, "name"));
            if (!name || strcmp(name, names[domain][i]) != 0) {
                fail("recents", domains[domain], "case name or order differs");
                continue;
            }
            if (!manifest_has(names[domain], counts[domain], name)) {
                fail("recents", name, "name missing from exact manifest");
            }
            for (size_t other = i + 1; other < counts[domain]; other++) {
                const char *other_name = jstr(jget(jat(cases, other), "name"));
                if (other_name && strcmp(name, other_name) == 0) fail("recents", name, "duplicate case name");
            }
            JValue *input = jnew(J_OBJECT);
            jset(input, "domain", jstring(domains[domain]));
            jset(input, "operation", jclone(jget(c, "operation")));
            jset(input, "input", jclone(jget(c, "input")));
            JValue *actual = project_case(persona_core_project_recents, input);
            if (!actual || !jequal(actual, jget(c, "expected"))) {
                fail("recents", name, "complete expected object differs");
            } else {
                replayed++;
            }
            jfree(actual);
            jfree(input);
        }
        jfree(doc);
    }
    if (replayed != 21) fail("recents", "all", "expected exactly 21 complete objects");

    /* Build the small negative input explicitly: this does not depend on fixture parser ownership. */
    JValue *negative = jnew(J_OBJECT);
    jset(negative, "domain", jstring("recent_conversations"));
    jset(negative, "operation", jstring("open"));
    JValue *fields = jnew(J_OBJECT);
    jset(fields, "before", jnew(J_ARRAY));
    jset(fields, "opened", jstring("s:m1/a"));
    jset(negative, "input", fields);
    JValue *actual = project_case(persona_core_project_recents, negative);
    JValue *expected = jnew(J_OBJECT);
    JValue *expected_after = jnew(J_ARRAY);
    jpush(expected_after, jstring("s:m1/a"));
    jset(expected, "after", expected_after);
    if (!actual || !jequal(actual, expected)) fail("recents", "negative_input", "positive control differs");
    jfree(expected);
    JValue *wrong = jnew(J_OBJECT);
    JValue *after = jnew(J_ARRAY);
    jpush(after, jstring("s:m1/wrong"));
    jset(wrong, "after", after);
    if (actual && jequal(actual, wrong)) fail("recents", "wrong_expectation", "wrong complete object compared equal");
    jfree(wrong);
    jfree(actual);
    jfree(negative);

    static const char *const malformed[] = {
        "{}",
        "{\"domain\":\"recent_conversations\",\"operation\":\"open\"}",
        "{\"domain\":\"recent_conversations\",\"operation\":\"unknown\",\"input\":{}}",
        "{\"domain\":\"unknown\",\"operation\":\"open\",\"input\":{}}",
        "{\"domain\":1,\"operation\":\"open\",\"input\":{}}",
        "{\"domain\":\"recent_conversations\",\"operation\":1,\"input\":{}}",
        "{\"domain\":\"recent_conversations\",\"operation\":\"open\",\"input\":[]}",
        "{\"domain\":\"recent_conversations\",\"operation\":\"open\",\"input\":{}}",
        "{\"domain\":\"recent_conversations\",\"operation\":\"open\",\"input\":{\"before\":1,\"opened\":\"s:m1/a\"}}",
        "not JSON",
    };
    for (size_t i = 0; i < sizeof(malformed) / sizeof(malformed[0]); i++) {
        expect_empty(persona_core_project_recents, "recents", "malformed", malformed[i]);
    }
    PersonaCoreBytes invalid_utf8 = persona_core_project_recents((const uint8_t *)"\xff", 1);
    if (invalid_utf8.data || invalid_utf8.length || invalid_utf8.capacity) {
        fail("recents", "invalid_utf8", "invalid UTF-8 did not return an empty buffer");
    }
    persona_core_bytes_free(invalid_utf8);
    puts("c-abi: recents 11 conversation + 10 setup complete expected objects; negatives rejected");
}

/* ---------- sync driver: independent fixed-width bincode for commands AND expected replies ---------- */

static void sync_bits(Buffer *b, uint64_t n, unsigned width) {
    for (unsigned i = 0; i < width; i++, n >>= 8) buf_char(b, (char)(n & 255));
}

static void sync_int(Buffer *b, const JValue *v, unsigned width) {
    long n;
    if (!jint(v, &n) || (width == 2 && (n < 0 || n > UINT16_MAX)) ||
        (width == 4 && (n < 0 || (uint64_t)n > UINT32_MAX))) { b->failed = 1; return; }
    sync_bits(b, (uint64_t)n, width);
}

static void sync_string(Buffer *b, const JValue *v) {
    if (!jstr(v)) { b->failed = 1; return; }
    sync_bits(b, v->u.string.length, 8);
    buf_put(b, v->u.string.text, v->u.string.length);
}

static void sync_bool(Buffer *b, const JValue *v) {
    int flag;
    if (!jbool(v, &flag)) { b->failed = 1; return; }
    buf_char(b, (char)flag);
}

static int sync_some(Buffer *b, const JValue *v) {
    int present = v && v->kind != J_NULL;
    buf_char(b, (char)present);
    return present;
}

static int sync_tag(Buffer *b, const JValue *v, const char *const names[]) {
    for (int i = 0; names[i]; i++) {
        if (jstr(v) && strcmp(jstr(v), names[i]) == 0) { sync_bits(b, (uint64_t)i, 4); return i; }
    }
    b->failed = 1;
    return -1;
}

static void sync_config(Buffer *b, const JValue *v) {
    sync_int(b, jget(v, "hub"), 8);
    sync_int(b, jget(v, "credential"), 8);
}

static void sync_timer(Buffer *b, const JValue *v) {
    static const char *const kinds[] = {"reconnect", "grace", "phase", "suspend", NULL};
    sync_tag(b, jget(v, "kind"), kinds);
    sync_int(b, jget(v, "id"), 8);
    sync_int(b, jget(v, "at"), 8);
}

static void sync_step(Buffer *b, const JValue *v) {
    static const char *const kinds[] = {"connect", "renew_credential", "foreground", "background", "wake_push",
        "ensure_connected", "reconnect_now", "network_path", "frame", "socket_health", "socket_failed", "tick", NULL};
    static const char *const frames[] = {"hello", "broadcast", "restarting", "private_extension", NULL};
    sync_bits(b, 1, 4); /* Step */
    sync_int(b, jget(v, "now"), 8);
    int kind = sync_tag(b, jget(v, "kind"), kinds);
    if (kind >= 8 && kind <= 10) sync_int(b, jget(v, "generation"), 8);
    switch (kind) {
        case 0: sync_config(b, jget(v, "config")); break;
        case 1: sync_int(b, jget(v, "old"), 8); sync_int(b, jget(v, "new"), 8); break;
        case 7: sync_bool(b, jget(v, "up")); break;
        case 8: {
            const JValue *meta = jget(v, "meta");
            sync_tag(b, jget(meta, "kind"), frames);
            if (sync_some(b, jget(meta, "stream"))) sync_string(b, jget(meta, "stream"));
            if (sync_some(b, jget(meta, "seq"))) sync_int(b, jget(meta, "seq"), 8);
            if (jget(meta, "resumed")) sync_bool(b, jget(meta, "resumed")); else buf_char(b, 0);
            break;
        }
        case 9: sync_bool(b, jget(v, "stalled")); break;
        case 10: {
            if (sync_some(b, jget(v, "close_code"))) sync_int(b, jget(v, "close_code"), 2);
            if (sync_some(b, jget(v, "http_status"))) sync_int(b, jget(v, "http_status"), 2);
            if (jget(v, "closed_quiet")) sync_bool(b, jget(v, "closed_quiet")); else buf_char(b, 0);
            const JValue *jitter = jget(v, "jitter");
            if (!jitter || jitter->kind != J_NUMBER) { b->failed = 1; return; }
            double value = strtod(jitter->u.number.text, NULL);
            uint64_t bits;
            _Static_assert(sizeof(value) == sizeof(bits), "sync jitter needs binary64");
            memcpy(&bits, &value, sizeof(bits));
            sync_bits(b, bits, 8);
            break;
        }
        case 11: sync_timer(b, jget(v, "timer")); break;
    }
    buf_char(b, 1); /* inspect */
}

static const char *const sync_phases[] = {"online", "waiting", "connecting", "rejected", NULL};

static void sync_state(Buffer *b, const JValue *v) {
    static const char *const sockets[] = {"idle", "connecting", "connected", "failed", NULL};
    const JValue *cursor = jget(v, "cursor"), *drop = jget(v, "drop"), *timers = jget(v, "timers");
    if (jcount(v) != 16 || !cursor || !drop || !jget(v, "config") || !timers || timers->kind != J_ARRAY) b->failed = 1;
    buf_char(b, 1); /* Some(state) */
    if (sync_some(b, jget(v, "config"))) sync_config(b, jget(v, "config"));
    sync_tag(b, jget(v, "socket"), sockets);
    sync_int(b, jget(v, "generation"), 8);
    if (sync_some(b, cursor)) { sync_string(b, jget(cursor, "stream")); sync_int(b, jget(cursor, "seq"), 8); }
    sync_bool(b, jget(v, "resumed"));
    sync_bool(b, jget(v, "stalled"));
    sync_bool(b, jget(v, "rejected"));
    sync_bool(b, jget(v, "restart_notice"));
    sync_int(b, jget(v, "backoff_ms"), 8);
    if (sync_some(b, drop)) {
        sync_int(b, jget(drop, "origin"), 8);
        sync_int(b, jget(drop, "since"), 8);
        sync_bool(b, jget(drop, "restart"));
        sync_int(b, jget(drop, "fast_tries"), 4);
        sync_int(b, jget(drop, "tries"), 4);
        sync_bool(b, jget(drop, "grace_over"));
    }
    sync_bool(b, jget(v, "background"));
    sync_bool(b, jget(v, "suspended"));
    sync_bool(b, jget(v, "network_up"));
    sync_tag(b, jget(v, "shown"), sync_phases);
    sync_int(b, jget(v, "timer_serial"), 8);
    sync_bits(b, jcount(timers), 8);
    for (size_t i = 0; i < jcount(timers); i++) sync_timer(b, jat(timers, i));
}

static void sync_actions(Buffer *b, const JValue *actions) {
    static const char *const names[] = {"open_socket", "close_socket", "send_ws", "did_connect", "ping", "schedule",
        "cancel_timer", "show_phase", NULL};
    static const char *const messages[] = {"client_hello", NULL};
    if (!actions || actions->kind != J_ARRAY) { b->failed = 1; return; }
    sync_bits(b, jcount(actions), 8);
    for (size_t i = 0; i < jcount(actions); i++) {
        const JValue *a = jat(actions, i);
        int tag = sync_tag(b, jget(a, "kind"), names);
        if (tag < 5) sync_int(b, jget(a, "generation"), 8);
        switch (tag) {
            case 0: {
                sync_config(b, jget(a, "config"));
                const JValue *query = jget(a, "query");
                if (!query || query->kind != J_ARRAY) b->failed = 1;
                sync_bits(b, jcount(query), 8);
                for (size_t j = 0; j < jcount(query); j++) {
                    const JValue *pair = jat(query, j);
                    if (jcount(pair) != 2) b->failed = 1;
                    sync_string(b, jat(pair, 0));
                    sync_string(b, jat(pair, 1));
                }
                break;
            }
            case 1: sync_int(b, jget(a, "code"), 2); break;
            case 2: sync_tag(b, jget(a, "message"), messages); break;
            case 3: sync_bool(b, jget(a, "refetch")); break;
            case 5: case 6: sync_timer(b, jget(a, "timer")); break;
            case 7: sync_tag(b, jget(a, "phase"), sync_phases); break;
        }
    }
}

static int sync_matches(PersonaCoreBytes result, const Buffer *expected) {
    return !expected->failed && expected->length > 0 && result.data && result.length == expected->length &&
        memcmp(result.data, expected->data, result.length) == 0;
}

static void check_sync(const char *fixtures) {
    static const struct { const char *file; size_t count; } topics[] = {
        {"event_cursor", 4}, {"lifecycle", 3}, {"reconnect_backoff", 4},
    };
    static const struct { const char *name; size_t steps; } manifest[] = {
        {"resumed_stream_and_replay", 11}, {"new_stream_full_and_unnumbered", 10}, {"config_and_credential", 11},
        {"empty_stream_hello_never_resumes", 4}, {"two_background_wakes", 11}, {"foreground_at_wake_deadline", 9},
        {"path_change_and_stalled_socket", 17}, {"ordinary_and_rejected", 17}, {"ordinary_drop", 13},
        {"restart_fast_window", 12}, {"restart_extends_an_existing_drop", 9},
    };
    size_t index = 0, steps = 0;
    for (size_t t = 0; t < sizeof(topics) / sizeof(*topics); t++) {
        char path[4096];
        snprintf(path, sizeof(path), "%s/sync-driver/%s.json", fixtures, topics[t].file);
        JValue *doc = load_json(path);
        const JValue *cases = jget(doc, "cases");
        long version;
        if (!jint(jget(doc, "version"), &version) || version != 1 || jcount(cases) != topics[t].count) {
            fail("sync", topics[t].file, "wrong version or case count"); jfree(doc); return;
        }
        for (size_t i = 0; i < jcount(cases); i++, index++) {
            const JValue *c = jat(cases, i), *input = jget(c, "input"), *events = jget(input, "events");
            const JValue *expected = jget(c, "expected");
            const char *name = jstr(jget(c, "name"));
            if (!name || index >= sizeof(manifest) / sizeof(*manifest) || strcmp(name, manifest[index].name) ||
                jcount(events) != manifest[index].steps || jcount(events) != jcount(expected)) {
                fail("sync", topics[t].file, "case or step manifest changed"); jfree(doc); return;
            }
            PersonaCore *core = persona_core_new((PersonaCoreHost){0}, NULL, 0);
            if (!core) { fail("sync", name, "create failed"); jfree(doc); return; }
            for (size_t j = 0; j <= jcount(events); j++) {
                Buffer command = {0}, want = {0};
                if (!j) {
                    sync_bits(&command, 0, 4); /* Start */
                    sync_string(&command, jget(input, "features"));
                    sync_state(&want, jget(input, "initial"));
                    sync_bits(&want, 0, 8);
                } else {
                    sync_step(&command, jat(events, j - 1));
                    sync_state(&want, jget(jat(expected, j - 1), "state"));
                    sync_actions(&want, jget(jat(expected, j - 1), "actions"));
                    steps++;
                }
                if (!command.failed && command.length) {
                    const uint8_t *bytes = (const uint8_t *)command.data;
                    PersonaCoreBytes bad = persona_core_sync(core, bytes, command.length - 1);
                    if (bad.data || bad.length || bad.capacity) fail("sync", name, "accepted truncated command");
                    persona_core_bytes_free(bad);
                    PersonaCoreBytes reply = persona_core_sync(core, bytes, command.length);
                    if (!sync_matches(reply, &want)) {
                        fprintf(stderr, "sync checkpoint %zu: ", j);
                        fail("sync", name, "complete reply bytes differ");
                    } else {
                        want.data[want.length - 1] ^= 1;
                        if (sync_matches(reply, &want)) fail("sync", name, "wrong expectation matched");
                    }
                    persona_core_bytes_free(reply);
                } else fail("sync", name, "invalid fixture command");
                buf_free(&command);
                buf_free(&want);
            }
            persona_core_free(core);
        }
        jfree(doc);
    }
    if (index != 11 || steps != 124) fail("sync", "manifest", "incomplete replay");
    if (!failures) printf("c-abi: sync driver %zu cases, %zu complete checkpoints; negatives rejected\n", index, steps);
}

/* The C consumer constructs the fixed-width bincode independently. Compare the entire launch and chat patches,
 * including the discriminants, unverified restore state and original repeated keys, after replacing the worker. */
static void wire_string(Buffer *b, const char *s) {
    sync_bits(b, strlen(s), 8);
    buf_str(b, s);
}

static void storage_send(PersonaCore *core, Buffer *action) {
    if (action->failed || !persona_core_dispatch(core, (const uint8_t *)action->data, action->length))
        fail("storage", "dispatch", "the worker did not accept the action");
    buf_free(action);
    *action = (Buffer){0};
}

static void storage_expect(PersonaCoreBytes bytes, Buffer *expected, const char *name) {
    if (expected->failed || !bytes.data || bytes.length != expected->length || memcmp(bytes.data, expected->data, bytes.length))
        fail("storage", name, "patch bytes differ");
    persona_core_bytes_free(bytes);
    buf_free(expected);
    *expected = (Buffer){0};
}

static void check_storage(void) {
    char dir[] = "/tmp/persona-c-cache-XXXXXX";
    if (!mkdtemp(dir)) { fail("storage", "sandbox", "could not create sandbox"); return; }
    const char *chat = "g|m/s";
    const char *raw = "{ \"id\":\"first\", \"id\":1, \"seq\":1 }";
    Buffer action = {0}, snapshot = {0}, expected = {0}, config = {0};
    PersonaCoreHost host = {0};
    PersonaCore *core = persona_core_new(host, NULL, 0); /* The original empty Config. */
    sync_bits(&action, 7, 4); wire_string(&action, "g"); wire_string(&action, dir); /* AddScope */
    storage_send(core, &action);
    sync_bits(&action, 9, 4); wire_string(&action, chat); /* OpenChatStored */
    storage_send(core, &action);
    sync_bits(&action, 2, 4); wire_string(&action, chat); sync_bits(&action, 0, 4); /* Chat / Latest */
    sync_bits(&action, strlen(raw) + 2, 8); buf_char(&action, '['); buf_str(&action, raw); buf_char(&action, ']');
    sync_bits(&action, 0, 4); /* no history or cursors */
    sync_bits(&action, 1, 1); sync_bits(&action, 1, 1); sync_bits(&action, 0, 2); /* backlog, Some(false), no more after */
    storage_send(core, &action);
    wire_string(&snapshot, "[]"); wire_string(&snapshot, "[ {\"session\":{}} ]"); wire_string(&snapshot, "[]");
    sync_bits(&snapshot, 0, 5); /* all optional fields absent */
    sync_bits(&action, 10, 4); wire_string(&action, "g"); buf_put(&action, snapshot.data, snapshot.length); sync_bits(&action, 40, 8);
    storage_send(core, &action);
    sync_bits(&action, 12, 4); sync_bits(&action, 41, 8); /* Tick before the deadline */
    storage_send(core, &action);
    sync_bits(&action, 13, 4); /* FlushStorage */
    storage_send(core, &action);
    if (!persona_core_flush(core, 5000)) fail("storage", "write", "flush timed out");
    persona_core_free(core);

    sync_bits(&config, 1, 8); wire_string(&config, "g"); wire_string(&config, dir);
    core = persona_core_new(host, (const uint8_t *)config.data, config.length);
    buf_free(&config);
    sync_bits(&action, 11, 4); wire_string(&action, "g"); /* RestoreLaunch */
    storage_send(core, &action);
    sync_bits(&action, 9, 4); wire_string(&action, chat);
    storage_send(core, &action);
    if (!persona_core_flush(core, 5000)) fail("storage", "read", "flush timed out");
    sync_bits(&expected, 1, 8); sync_bits(&expected, 1, 1); buf_put(&expected, snapshot.data, snapshot.length); sync_bits(&expected, 41, 8);
    buf_free(&snapshot);
    storage_expect(persona_core_drain_launch(core, (const uint8_t *)"g", 1), &expected, "launch");
    sync_bits(&expected, 0, 8); sync_bits(&expected, 0, 1);
    storage_expect(persona_core_drain_launch(core, (const uint8_t *)"g", 1), &expected, "consumed");
    sync_bits(&expected, 2, 8); sync_bits(&expected, 1, 8); /* version, covered */
    sync_bits(&expected, 0, 1); sync_bits(&expected, 1, 1); sync_bits(&expected, 0, 1); /* no history, Some(false) */
    sync_bits(&expected, 1, 1); sync_bits(&expected, 0, 2); /* loaded, unverified, no ack */
    sync_bits(&expected, 1, 8); sync_bits(&expected, 1, 4); sync_bits(&expected, 0, 4); /* one insert at index zero */
    wire_string(&expected, "first"); wire_string(&expected, raw);
    storage_expect(persona_core_drain(core, (const uint8_t *)chat, strlen(chat)), &expected, "chat");
    persona_core_free(core);
    const char *files[] = {"snapshot.bin", "chats/m__s.bin", "chats", "manifest.json"};
    for (size_t i = 0; i < sizeof(files) / sizeof(files[0]); i++) {
        char path[128];
        snprintf(path, sizeof(path), "%s/%s", dir, files[i]);
        if (remove(path)) fail("storage", files[i], "expected cache entry absent or directory not empty");
    }
    if (rmdir(dir)) fail("storage", "cleanup", "unexpected files left in sandbox");
    if (!failures) puts("c-abi: scoped cache, launch and repeated-key chat restored across workers");
}

/* Independent calls through the checked-in header. The fixture adapter expands the compact
 * spec directives without loading Rust. For clipping even the document's exact bytes matter. */
static int message_matches(Projection project, PersonaCoreBytes bytes, const JValue *actual, const JValue *expected) {
    if (!actual || !expected) return 0;
    if (project != persona_core_project_input_clip) return jequal(actual, expected);
    return jstr(expected) && bytes.length <= 24576 && bytes.length == expected->u.string.length &&
        !memcmp(bytes.data, jstr(expected), bytes.length);
}

static void check_messages(const char *cases_path, const char *manifest_path) {
    static const struct {
        const char *suite, *key;
        size_t count;
        Projection project;
    } suites[] = {
        {"forward", "forward", 12, persona_core_project_forward},
        {"time_rule", "time_rule", 12, persona_core_project_time_rule},
        {"go", "input_clip", 21, persona_core_project_input_clip},
        {"sdk", "input_clip", 21, persona_core_project_input_clip},
    };
    JValue *doc = load_json(cases_path), *manifest = load_json(manifest_path);
    if (jcount(doc) != 4 || jcount(manifest) != 3) fail("messages", "manifest", "wrong suite set");
    for (size_t s = 0; s < sizeof(suites) / sizeof(suites[0]); ++s) {
        const char *suite = suites[s].suite;
        const JValue *cases = jget(doc, suite), *names = jget(manifest, suites[s].key);
        Projection project = suites[s].project;
        if (!ordered_manifest_matches(cases, names, suites[s].count)) {
            fail("messages", suite, "incomplete or reordered manifest");
            continue;
        }
        reject_swapped_names("messages", suite, cases, names);
        size_t matched = 0;
        for (size_t i = 0; i < jcount(cases); ++i) {
            const JValue *row = jat(cases, i), *input = jget(row, "input"), *want = jget(row, "expected");
            const char *name = jstr(jget(row, "name"));
            if (!input || !want) { fail(suite, name, "missing request or expectation"); continue; }
            Buffer bytes = {0};
            write_json(&bytes, input, 0);
            if (bytes.failed) { fail(suite, name, "cannot encode request"); buf_free(&bytes); continue; }
            PersonaCoreBytes result = project((const uint8_t *)bytes.data, bytes.length);
            JValue *got = result.data && result.length ? json_parse(result.data, result.length) : NULL;
            const char *mode = jstr(jget(input, "encoding"));
            if (project == persona_core_project_input_clip && (!mode || strcmp(mode, suite)))
                fail(suite, name, "wrong input encoding");
            if (message_matches(project, result, got, want)) matched++;
            else fail(suite, name, "complete result mismatch");
            if (i < 2 && message_matches(project, result, got, jget(jat(cases, 1 - i), "expected")))
                fail(suite, name, "swapped expectations not detected");
            jfree(got);
            persona_core_bytes_free(result);
            buf_free(&bytes);
        }
        if (matched != suites[s].count) fail("messages", suite, "incomplete replay");
        printf("c-abi: %s/%s %zu/%zu complete results\n", suites[s].key, suite, matched, suites[s].count);
        check_display_errors(project, suite);
        PersonaCoreBytes bad = project(NULL, 1);
        if (bad.data || bad.length || bad.capacity) fail(suite, "null", "accepted null with nonzero length");
        persona_core_bytes_free(bad);
    }
    expect_empty(persona_core_project_forward, "forward", "over limit", "{\"operation\":\"budget\",\"count\":31}");
    expect_empty(persona_core_project_time_rule, "time_rule", "no calendar",
                 "{\"at\":\"2026-12-31T12:00:00Z\",\"now\":\"2027-01-01T12:00:00Z\"}");
    expect_empty(persona_core_project_input_clip, "input_clip", "invalid document", "{\"encoding\":\"go\",\"json\":\"[\"}");
    jfree(manifest);
    jfree(doc);
}

static void check_rewind_edit(const char *fixtures, const char *manifest_path) {
    static const struct {
        const char *operation, *flag;
        size_t count;
    } suites[] = {
        {"eligibility", "can_edit_in_place", 36},
        {"rewind_points", "restores_text", 26},
        {"branch_view", "composer_read_only", 8},
    };
    Projection project = persona_core_project_rewind_edit;
    JValue *manifest = load_json(manifest_path);
    if (!manifest || manifest->kind != J_OBJECT || jcount(manifest) != 3) {
        fail("rewind_edit", "manifest", "expected three suites");
        jfree(manifest);
        return;
    }
    for (size_t s = 0; s < sizeof(suites) / sizeof(suites[0]); ++s) {
        const char *op = suites[s].operation;
        char path[4096];
        snprintf(path, sizeof(path), "%s/rewind-edit/%s.json", fixtures, op);
        JValue *doc = load_json(path);
        const JValue *cases = jget(doc, "cases"), *names = jget(manifest, op);
        long version = 0;
        if (!jint(jget(doc, "version"), &version) || version != 1 ||
            !ordered_manifest_matches(cases, names, suites[s].count)) {
            fail("rewind_edit", op, "version, case names or order differ");
            jfree(doc);
            continue;
        }
        reject_swapped_names("rewind_edit", op, cases, names);
        size_t matched = 0;
        for (size_t i = 0; i < suites[s].count; ++i) {
            const JValue *row = jat(cases, i), *want = jget(row, "expected");
            const char *name = jstr(jat(names, i));
            JValue *request = jnew(J_OBJECT);
            if (!jset(request, "operation", jstring(op)) || !jset(request, "input", jclone(jget(row, "input")))) {
                fail(op, name, "cannot encode request");
                jfree(request);
                continue;
            }
            JValue *actual = project_case(project, request);
            int flag = 0;
            if (!actual || !jbool(jget(want, suites[s].flag), &flag) || !jequal(actual, want)) {
                fail(op, name, "complete projection differs");
            } else {
                ++matched;
                JValue *wrong = jclone(want);
                if (!jset(wrong, suites[s].flag, jbool_value(!flag)) || jequal(actual, wrong))
                    fail(op, name, "flipped decision not detected");
                jfree(wrong);
            }
            jfree(actual);
            jfree(request);
        }
        if (matched != suites[s].count) fail("rewind_edit", op, "incomplete replay");
        printf("c-abi: rewind_edit/%s %zu/%zu complete results; swapped manifest rejected\n", op, matched, suites[s].count);
        jfree(doc);
    }
    jfree(manifest);
    check_display_errors(project, "rewind_edit");
    PersonaCoreBytes bad = project(NULL, 1);
    if (bad.data || bad.length || bad.capacity) fail("rewind_edit", "null", "accepted null with nonzero length");
    persona_core_bytes_free(bad);
    expect_empty(project, "rewind_edit", "unknown operation", "{\"operation\":\"edit\",\"input\":{}}");
    expect_empty(project, "rewind_edit", "wrong shape", "{\"operation\":\"eligibility\",\"input\":[]}");
}

/* JSON has one number type. Compare all fields, allowing e.g. 2 vs 2.0 in slot coordinates
 * and the binary64 rounding of a dollar difference. Other suites keep exact spelling. */
static int projection_within(const JValue *got, const JValue *want, double tolerance) {
    if (!got || !want || got->kind != want->kind || jcount(got) != jcount(want)) return 0;
    if (want->kind == J_NUMBER) {
        double a = strtod(got->u.number.text, NULL), b = strtod(want->u.number.text, NULL);
        return isfinite(a) && isfinite(b) && fabs(a - b) <= tolerance;
    }
    if (want->kind == J_OBJECT) {
        for (size_t i = 0; i < jcount(want); ++i) {
            const JMember *member = &want->u.object.members[i];
            if (!projection_within(jget(got, member->key), member->value, tolerance)) return 0;
        }
        return 1;
    }
    if (want->kind == J_ARRAY) {
        for (size_t i = 0; i < jcount(want); ++i)
            if (!projection_within(jat(got, i), jat(want, i), tolerance)) return 0;
        return 1;
    }
    return jequal(got, want);
}

static int projection_close(const JValue *got, const JValue *want) {
    return projection_within(got, want, 1e-9);
}

static JValue *pick_fields(const JValue *source, const char *const keys[]) {
    JValue *result = jnew(J_OBJECT);
    for (size_t i = 0; keys[i]; ++i) {
        const JValue *value = jget(source, keys[i]);
        if (value && !jset(result, keys[i], jclone(value))) { jfree(result); return NULL; }
    }
    return result;
}

static int replay_publication(const JValue *row, const char *name) {
    const char *const retained[] = {"hub", NULL};
    const char *const fields[] = {"mode", "state", "final_done", "end", NULL};
    JValue *input = pick_fields(row, retained);
    JValue *want = pick_fields(jget(row, "transcription"), fields);
    JValue *actual = project_case(persona_core_project_minutes_wait, input);
    int ok = projection_close(actual, want);
    if (!ok) fail("minutes_wait", name, "published progress differs");
    jfree(actual);
    jfree(want);
    jfree(input);
    return ok;
}

static void check_layout_wait_cache(const char *fixtures, const char *manifest_path) {
    static const struct {
        const char *kind, *file, *input, *control;
        size_t count;
        Projection project;
    } suites[] = {
        {"graph_layout", "graph-layout", "graph", "size", 19, persona_core_project_graph_layout},
        {"minutes_wait", "minutes-wait", NULL, "line", 17, persona_core_project_minutes_wait},
        {"prompt_cache", "prompt-cache", "input", "extra_usd", 6, persona_core_project_prompt_cache},
    };
    const char *const display[] = {"transcription", "minutes_state", "has_minutes", NULL};
    JValue *manifest = load_json(manifest_path);
    if (!manifest || manifest->kind != J_OBJECT || jcount(manifest) != 3) {
        fail("layout_wait_cache", "manifest", "expected three suites");
        jfree(manifest);
        return;
    }
    size_t publications = 0;
    for (size_t s = 0; s < sizeof(suites) / sizeof(suites[0]); ++s) {
        const char *kind = suites[s].kind;
        Projection project = suites[s].project;
        char path[4096];
        snprintf(path, sizeof(path), "%s/%s/cases.json", fixtures, suites[s].file);
        JValue *doc = load_json(path);
        const JValue *cases = jget(doc, "cases"), *names = jget(manifest, kind);
        long version = 0;
        if (!jint(jget(doc, "version"), &version) || version != 1 ||
            !ordered_manifest_matches(cases, names, suites[s].count)) {
            fail(kind, "manifest", "version, case names or order differ");
            jfree(doc);
            continue;
        }
        reject_swapped_names(kind, "manifest", cases, names);
        size_t matched = 0;
        for (size_t i = 0; i < suites[s].count; ++i) {
            const JValue *row = jat(cases, i), *want = jget(row, "expected");
            const char *name = jstr(jat(names, i));
            JValue *input = suites[s].input ? jclone(jget(row, suites[s].input)) : pick_fields(row, display);
            JValue *actual = project_case(project, input);
            if (!projection_close(actual, want)) {
                fail(kind, name, "complete projection differs");
            } else {
                ++matched;
                JValue *wrong = jclone(want);
                if (!jset(wrong, suites[s].control, jnumber(-1)) || projection_close(actual, wrong))
                    fail(kind, name, "changed expectation not detected");
                jfree(wrong);
            }
            jfree(actual);
            jfree(input);
            if (!suites[s].input && jget(row, "hub")) publications += replay_publication(row, name);
        }
        if (matched != suites[s].count) fail(kind, "cases", "incomplete replay");
        check_display_errors(project, kind);
        PersonaCoreBytes bad = project(NULL, 1);
        if (bad.data || bad.length || bad.capacity) fail(kind, "null", "accepted null with nonzero length");
        persona_core_bytes_free(bad);
        printf("c-abi: %s %zu/%zu complete results; swapped manifest rejected\n", kind, matched, suites[s].count);
        jfree(doc);
    }
    if (publications != 10) fail("minutes_wait", "hub", "incomplete publication replay");
    const char undecided[] = "{\"hub\":{\"mode\":\"\"}}";
    PersonaCoreBytes view = persona_core_project_minutes_wait((const uint8_t *)undecided, sizeof(undecided) - 1);
    if (!view.data || view.length != 4 || memcmp(view.data, "null", 4))
        fail("minutes_wait", "undecided", "expected JSON null, not a failed call");
    persona_core_bytes_free(view);
    printf("c-abi: minutes_wait/hub %zu/10 published views\n", publications);
    jfree(manifest);
}

/* Each manifest expands the original fixtures without Rust. Only the request crosses the ABI. */
typedef struct { const char *operation; size_t count; Projection project; } ReplaySuite;

static int replay_matches(const char *op, const JValue *actual, const JValue *want) {
    if (!actual || !want) return 0;
    if (strcmp(op, "gcj02")) return jequal(actual, want);
    if (jcount(actual) != 2 || jcount(want) != 2) return 0;
    const char *axes[] = {"lat", "lon"};
    for (size_t i = 0; i < 2; ++i) {
        const JValue *a = jget(actual, axes[i]), *b = jget(want, axes[i]);
        if (!a || !b || a->kind != J_NUMBER || b->kind != J_NUMBER) return 0;
        double error = fabs(strtod(a->u.number.text, NULL) - strtod(b->u.number.text, NULL));
        if (!isfinite(error) || error >= 1e-8) return 0;
    }
    return 1;
}

static void check_expanded(const char *domain, const char *manifest_path, const ReplaySuite *suites, size_t count) {
    JValue *doc = load_json(manifest_path);
    const JValue *cases = jget(doc, "cases"), *names = jget(doc, "names");
    if (jcount(doc) != 2 || jcount(cases) != count || jcount(names) != count)
        fail(domain, "manifest", "wrong suite set");
    for (size_t s = 0; s < count; ++s) {
        const char *op = suites[s].operation;
        const JValue *rows = jget(cases, op), *ordered = jget(names, op);
        Projection project = suites[s].project;
        if (!ordered_manifest_matches(rows, ordered, suites[s].count)) {
            fail(op, "manifest", "missing or reordered cases");
            continue;
        }
        if (suites[s].count > 1) reject_swapped_names(op, "manifest", rows, ordered);
        size_t matched = 0;
        for (size_t i = 0; i < jcount(rows); ++i) {
            const JValue *row = jat(rows, i), *request = jget(row, "input"), *want = jget(row, "expected");
            const char *name = jstr(jat(ordered, i));
            JValue *actual = project_case(project, request);
            if (!text_is(jget(request, "operation"), op) || !replay_matches(op, actual, want)) {
                fail(op, name, "complete result differs");
            } else {
                ++matched;
                JValue *wrong = want->kind == J_NULL ? jbool_value(0) : jclone(want);
                if (wrong && wrong->kind == J_ARRAY) jpush(wrong, jbool_value(0));
                else if (want->kind != J_NULL && !jset(wrong, "unexpected", jbool_value(1)))
                    fail(op, name, "cannot mutate expectation");
                if (!wrong || replay_matches(op, actual, wrong)) fail(op, name, "wrong result not detected");
                jfree(wrong);
            }
            jfree(actual);
        }
        if (matched != suites[s].count) fail(op, "manifest", "incomplete replay");
        printf("c-abi: %s %zu/%zu complete results\n", op, matched, suites[s].count);
        if (s && suites[s - 1].project == project) continue;
        check_display_errors(project, op);
        PersonaCoreBytes bad = project(NULL, 1);
        if (bad.data || bad.length || bad.capacity) fail(op, "null", "accepted null with nonzero length");
        persona_core_bytes_free(bad);
        /* Pad a valid request, so a parser ignoring the byte limit would succeed. */
        Buffer over = {0};
        write_json(&over, jget(jat(rows, 0), "input"), 0);
        while (!over.failed && over.length < 512 * 1024 + 1) buf_str(&over, "                ");
        if (over.failed) fail(op, "overflow", "cannot build over-budget request");
        else {
            bad = project((const uint8_t *)over.data, 512 * 1024 + 1);
            if (bad.data || bad.length || bad.capacity) fail(op, "overflow", "accepted over-budget request");
            persona_core_bytes_free(bad);
        }
        buf_free(&over);
    }
    jfree(doc);
}

static void check_session_provider_inbox(const char *manifest_path) {
    static const ReplaySuite suites[] = {
        {"detail", 21, persona_core_project_session_info},
        {"errors", 18, persona_core_project_session_info},
        {"server", 14, persona_core_project_session_info},
        {"encode", 7, persona_core_project_provider_import_link},
        {"links", 54, persona_core_project_provider_import_link},
        {"presence", 6, persona_core_project_inbox_sources},
        {"options", 1, persona_core_project_inbox_sources},
    };
    check_expanded("session_provider_inbox", manifest_path, suites, sizeof(suites) / sizeof(*suites));
    expect_empty(persona_core_project_session_info, "errors", "bad status",
        "{\"operation\":\"errors\",\"input\":{\"target\":{\"machine_id\":\"m\",\"session_id\":\"s\"},\"status\":600,\"body\":\"{}\"}}");
}

/* Export shares its meta and words across cases. Neither the fixture's name nor
 * the expected Markdown is passed into Rust. */
static JValue *export_request(const JValue *doc, const JValue *row) {
    const char *const fields[] = {"items", "work", "partial", NULL};
    JValue *input = pick_fields(row, fields);
    if (!jset(input, "meta", jclone(jget(doc, "meta"))) || !jset(input, "words", jclone(jget(doc, "words"))) ||
        !jset(input, "time", jstring("utc"))) {
        jfree(input);
        return NULL;
    }
    return input;
}

static void check_chat_projections(const char *fixtures, const char *manifest_path) {
    static const struct {
        const char *kind, *file, *control;
        size_t count;
        Projection project;
    } suites[] = {
        {"bot_sessions", "bot-sessions", "state", 30, persona_core_project_bot_sessions},
        {"passed_up_cards", "passed-up-cards", "main", 13, persona_core_project_passed_up_cards},
        {"chat_export", "chat-export", NULL, 5, persona_core_project_chat_export},
    };
    JValue *manifest = load_json(manifest_path);
    if (!manifest || manifest->kind != J_OBJECT || jcount(manifest) != 3) {
        fail("chat_projections", "manifest", "expected three suites");
        jfree(manifest);
        return;
    }
    for (size_t s = 0; s < sizeof(suites) / sizeof(suites[0]); ++s) {
        const char *kind = suites[s].kind;
        Projection project = suites[s].project;
        int markdown = project == persona_core_project_chat_export;
        char path[4096];
        snprintf(path, sizeof(path), "%s/%s/cases.json", fixtures, suites[s].file);
        JValue *doc = load_json(path);
        const JValue *cases = jget(doc, "cases"), *names = jget(manifest, kind);
        long version = 0;
        if ((!markdown && (!jint(jget(doc, "version"), &version) || version != 1)) ||
            !ordered_manifest_matches(cases, names, suites[s].count)) {
            fail(kind, "manifest", "version, case names or order differ");
            jfree(doc);
            continue;
        }
        reject_swapped_names(kind, "manifest", cases, names);
        size_t matched = 0;
        for (size_t i = 0; i < suites[s].count; ++i) {
            const JValue *row = jat(cases, i), *want = jget(row, markdown ? "markdown" : "expected");
            const char *name = jstr(jat(names, i));
            JValue *input = markdown ? export_request(doc, row) : jclone(jget(row, "input"));
            JValue *actual = project_case(project, input);
            if (!actual || !want || !jequal(actual, want)) {
                fail(kind, name, "complete projection differs");
            } else {
                ++matched;
                JValue *wrong = markdown ? jstring("# Wrong\n") : jclone(want);
                if (!wrong || (!markdown && !jset(wrong, suites[s].control, jnumber(-1))) || jequal(actual, wrong))
                    fail(kind, name, "changed expectation not detected");
                jfree(wrong);
            }
            jfree(input);
            jfree(actual);
        }
        if (matched != suites[s].count) fail(kind, "cases", "incomplete replay");
        check_display_errors(project, kind);
        PersonaCoreBytes bad = project(NULL, 1);
        if (bad.data || bad.length || bad.capacity) fail(kind, "null", "accepted null with nonzero length");
        persona_core_bytes_free(bad);
        printf("c-abi: %s %zu/%zu complete results; swapped manifest rejected\n", kind, matched, suites[s].count);
        jfree(doc);
    }
    jfree(manifest);
}

/* The host resolves local days before it invokes this client. The manifest pins fixture
 * names separately from those expanded requests; none of the answers cross the ABI. */
static void check_due_decay_scroll(const char *path) {
    static const struct {
        const char *suite, *key;
        size_t count;
        Projection project;
    } suites[] = {
        {"due_board", "due", 9, persona_core_project_due_groups},
        {"due_personal", "due", 9, persona_core_project_due_groups},
        {"due_calendar", "due", 9, persona_core_project_due_groups},
        {"due_join", "due", 9, persona_core_project_due_groups},
        {"due_fallback", "due", 9, persona_core_project_due_groups},
        {"due_wait", "wait", 9, persona_core_project_due_groups},
        {"stats", "stats", 4, persona_core_project_attention_decay},
        {"policy", "policy", 11, persona_core_project_attention_decay},
        {"decode", "valid", 9, persona_core_project_screen_input},
        {"encode", "valid", 9, persona_core_project_screen_input},
        {"invalid", "invalid", 6, persona_core_project_screen_input},
    };
    JValue *doc = load_json(path);
    const JValue *all = jget(doc, "cases"), *manifest = jget(doc, "manifest");
    if (jcount(doc) != 2 || jcount(all) != sizeof(suites) / sizeof(*suites) || jcount(manifest) != 6)
        fail("due_decay_scroll", "manifest", "wrong suite set");
    for (size_t s = 0; s < sizeof(suites) / sizeof(*suites); ++s) {
        const char *suite = suites[s].suite;
        const JValue *rows = jget(all, suite), *names = jget(manifest, suites[s].key);
        if (!ordered_manifest_matches(rows, names, suites[s].count)) {
            fail("due_decay_scroll", suite, "incomplete or reordered manifest");
            continue;
        }
        reject_swapped_names("due_decay_scroll", suite, rows, names);
        Projection project = suites[s].project;
        size_t matched = 0;
        for (size_t i = 0; i < jcount(rows); ++i) {
            const JValue *row = jat(rows, i), *want = jget(row, "expected");
            JValue *got = project_case(project, jget(row, "input"));
            const char *name = jstr(jat(names, i));
            if (!got || !want || !jequal(got, want)) fail(suite, name, "complete result mismatch");
            else matched++;
            if (i == 0 && got && want) {
                JValue *wrong = want->kind == J_OBJECT ? jclone(want) : jstring("not the expected scalar");
                if (!wrong || (wrong->kind == J_OBJECT && !jset(wrong, "unexpected", jbool_value(1))) || jequal(got, wrong))
                    fail(suite, name, "wrong answer not detected");
                jfree(wrong);
            }
            jfree(got);
        }
        printf("c-abi: %s %zu/%zu complete results\n", suite, matched, suites[s].count);
        if (s > 0 && suites[s-1].project == project) continue;
        check_display_errors(project, suite);
        PersonaCoreBytes bad = project(NULL, 1);
        if (bad.data || bad.length || bad.capacity) fail(suite, "null", "accepted null with nonzero length");
        persona_core_bytes_free(bad);
    }
    expect_empty(persona_core_project_due_groups, "due", "missing clock", "{\"operation\":\"wait\",\"tried\":1}");
    expect_empty(persona_core_project_attention_decay, "policy", "missing notice", "{\"policy\":{\"config\":{},\"stats\":[]}}");
    expect_empty(persona_core_project_screen_input, "scroll", "invalid hex", "{\"operation\":\"decode\",\"hex\":\"xx\"}");
    jfree(doc);
}

/* Encode the fixture message independently of the decoder output. Unknown link
 * projections expose just the code; only their opaque body comes from the frame. */
static int frame_round_trip(Projection project, const JValue *input, const JValue *expected, int exact) {
    JValue *message = jclone(expected);
    const char *type = jstr(jget(message, "type"));
    if (!type) { jfree(message); return 0; }
    if (project == persona_core_project_screen_link && !strcmp(type, "unknown")) {
        const char *hex = jstr(jget(input, "frame_hex"));
        if (!hex || strlen(hex) < 10 || !jset(message, "body_hex", jstring(hex + 10))) {
            jfree(message);
            return 0;
        }
    }
    JValue *request = jnew(J_OBJECT);
    if (!jset(request, "encode", message)) { jfree(request); return 0; }
    JValue *encoded = project_case(project, request);
    JValue *decoded = project_case(project, encoded);
    int ok = decoded && jequal(decoded, expected) && (!exact || jequal(encoded, input));
    jfree(decoded);
    jfree(encoded);
    jfree(request);
    return ok;
}

static void check_approval_screen(const char *fixtures, const char *manifest_path) {
    static const struct {
        const char *kind, *file;
        size_t count, exact;
        Projection project;
    } suites[] = {
        {"ios_current", "approval/ios_current.json", 40, 0, persona_core_project_approval_policy},
        {"unified", "approval/unified.json", 40, 0, persona_core_project_approval_policy},
        {"screen_link", "screen-link/messages.json", 17, 14, persona_core_project_screen_link},
        {"screen_video", "screen-video/messages.json", 20, 8, persona_core_project_screen_video},
    };
    JValue *manifest = load_json(manifest_path);
    if (!manifest || manifest->kind != J_OBJECT || jcount(manifest) != 4) {
        fail("approval_screen", "manifest", "expected four suites");
        jfree(manifest);
        return;
    }
    for (size_t s = 0; s < sizeof(suites) / sizeof(*suites); ++s) {
        const char *kind = suites[s].kind;
        Projection project = suites[s].project;
        int policy = project == persona_core_project_approval_policy;
        char path[4096];
        snprintf(path, sizeof(path), "%s/%s", fixtures, suites[s].file);
        JValue *doc = load_json(path);
        const JValue *cases = jget(doc, "cases"), *names = jget(manifest, kind);
        long version = 0;
        if (!jint(jget(doc, policy ? "schema_version" : "version"), &version) || version != 1 ||
            !ordered_manifest_matches(cases, names, suites[s].count)) {
            fail(kind, "manifest", "version, case names or order differ");
            jfree(doc);
            continue;
        }
        reject_swapped_names(kind, "manifest", cases, names);
        size_t matched = 0, byte_exact = 0;
        for (size_t i = 0; i < suites[s].count; ++i) {
            const JValue *row = jat(cases, i), *input = jget(row, "input"), *want = jget(row, "expected");
            const char *name = jstr(jat(names, i));
            JValue *got = project_case(project, input);
            int exact = 0;
            if (!got || !want || !jequal(got, want)) {
                fail(kind, name, "complete result differs");
            } else if (!policy && (!jbool(jget(row, "exact"), &exact) || !frame_round_trip(project, input, want, exact))) {
                fail(kind, name, "encoded frame differs or cannot be decoded");
            } else {
                ++matched;
                if (exact) ++byte_exact;
                JValue *wrong = jclone(want);
                if (!jset(wrong, policy ? "actions" : "type", jnew(J_NULL)) || jequal(got, wrong))
                    fail(kind, name, "changed expectation not detected");
                jfree(wrong);
            }
            jfree(got);
        }
        if (matched != suites[s].count || byte_exact != suites[s].exact) fail(kind, "cases", "incomplete replay");
        check_display_errors(project, kind);
        PersonaCoreBytes bad = project(NULL, 1);
        if (bad.data || bad.length || bad.capacity) fail(kind, "null", "accepted null with nonzero length");
        persona_core_bytes_free(bad);
        if (!policy) {
            expect_empty(project, kind, "truncated", "{\"frame_hex\":\"0000000201\"}");
            expect_empty(project, kind, "bad_encode", "{\"encode\":{\"type\":\"unknown\",\"code\":256,\"body_hex\":\"\"}}");
            expect_empty(project, kind, "unexpected_field", project == persona_core_project_screen_video
                ? "{\"encode\":{\"type\":\"update\",\"pause\":true}}"
                : "{\"encode\":{\"type\":\"attach\",\"token\":\"t\",\"extra\":1}}");
        }
        printf("c-abi: %s %zu/%zu complete results (%zu byte-exact); swapped manifest rejected\n",
               kind, matched, suites[s].count, byte_exact);
        jfree(doc);
    }
    jfree(manifest);
}

static void check_todo_comments_map(const char *manifest_path) {
    static const ReplaySuite suites[] = {
        {"outcome", 24, persona_core_project_todo_writes},
        {"settle", 3, persona_core_project_todo_writes},
        {"write", 8, persona_core_project_comments},
        {"read", 6, persona_core_project_comments},
        {"descriptor", 9, persona_core_project_map_tiles},
        {"gcj02", 11, persona_core_project_map_tiles},
    };
    check_expanded("todo_comments_map", manifest_path, suites, sizeof(suites) / sizeof(*suites));
    expect_empty(persona_core_project_todo_writes, "outcome", "missing status",
        "{\"operation\":\"outcome\",\"input\":{\"op_id\":\"\",\"route\":\"message\"}}");
    expect_empty(persona_core_project_comments, "write", "positional comment",
        "{\"operation\":\"write\",\"input\":{\"comments\":[[\"a\",\"b\"]],\"text\":\"\"}}");
    expect_empty(persona_core_project_map_tiles, "gcj02", "missing longitude",
        "{\"operation\":\"gcj02\",\"input\":{\"lat\":1}}");
}

/* Each timeline is one independent request. Strip expected values before the call,
 * including explicit nulls, then check the complete ordered reply after it. */
static int replay_tier_case(Projection project, const JValue *doc) {
    const char *const events[] = {"frame", "decoded", "shown", "pathChanged", "take", NULL};
    const char *const decisions[] = {"helper", "tick", "path", "setBias", "setBudget", NULL};
    int ladder = project == persona_core_project_screen_tier_ladder;
    int policy = project == persona_core_project_screen_tier_policy;
    JValue *input = ladder ? jclone(jget(doc, "input")) : jnew(J_OBJECT);
    JValue *want = ladder ? jclone(jget(doc, "expected")) : jnew(policy ? J_OBJECT : J_ARRAY);
    int ok = input && want;
    if (ok && !ladder) {
        const JValue *steps = jget(doc, "steps");
        ok = steps && steps->kind == J_ARRAY && jset(input, "steps", jnew(J_ARRAY));
        if (ok && policy) {
            ok = jset(input, "init", jclone(jget(doc, "init"))) &&
                 jset(want, "start", jclone(jget(doc, "start"))) && jset(want, "changes", jnew(J_ARRAY));
        }
        JValue *queries = jget(input, "steps"), *answers = policy ? jget(want, "changes") : want;
        for (size_t i = 0; ok && i < jcount(steps); ++i) {
            const JValue *step = jat(steps, i), *answer = jget(step, "expected");
            int responds = policy ? !jget(step, "helper") : !!jget(step, "take");
            JValue *query = pick_fields(step, policy ? decisions : events);
            ok = jcount(query) == 1 && !!answer == responds && jcount(step) == 1u + responds;
            jpush(queries, query);
            if (answer) {
                size_t before = jcount(answers);
                jpush(answers, jclone(answer));
                ok = ok && jcount(answers) == before + 1;
            }
            ok = ok && jcount(queries) == i + 1;
        }
        ok = ok && (policy || jcount(answers) > 0);
    }
    JValue *got = ok ? project_case(project, input) : NULL;
    ok = projection_within(got, want, 1e-6);
    if (ok) {
        JValue *first = policy ? jget(want, "start") : jat(want, 0);
        ok = jset(first, policy || ladder ? "width" : "frames", jnumber(-1)) && !projection_within(got, want, 1e-6);
    }
    if (ok) {
        /* A valid request with only an injected answer added must fail with the empty sentinel. */
        Buffer injected = {0};
        ok = jset(input, "expected", jnew(J_NULL));
        write_canonical(&injected, input);
        if (ok && !injected.failed) {
            expect_empty(project, "screen_tiers", jstr(jget(doc, "name")), injected.data);
        } else {
            ok = 0;
        }
        buf_free(&injected);
    }
    jfree(got);
    jfree(want);
    jfree(input);
    return ok;
}

static void check_screen_tiers(const char *fixtures, const char *manifest_path) {
    static const struct { const char *kind; size_t count; Projection project; } suites[] = {
        {"ladder", 13, persona_core_project_screen_tier_ladder},
        {"signals", 14, persona_core_project_screen_tier_signals},
        {"policy", 29, persona_core_project_screen_tier_policy},
    };
    JValue *manifest = load_json(manifest_path);
    if (jcount(manifest) != 3 || !jget(manifest, "ladder") || !jget(manifest, "signals") || !jget(manifest, "policy")) {
        fail("screen_tiers", "manifest", "expected ladder, signals and policy");
        jfree(manifest);
        return;
    }
    for (size_t s = 0; s < sizeof(suites) / sizeof(*suites); ++s) {
        const char *kind = suites[s].kind;
        Projection project = suites[s].project;
        const JValue *names = jget(manifest, kind);
        if (names->kind != J_ARRAY || jcount(names) != suites[s].count) {
            fail("screen_tiers", "manifest", "wrong number of scenario files");
            continue;
        }
        size_t matched = 0;
        const char *previous = "";
        for (size_t i = 0; i < jcount(names); ++i) {
            const JValue *entry = jat(names, i);
            const char *name = jstr(entry);
            if (!name || strcmp(previous, name) >= 0 ||
                strspn(name, "abcdefghijklmnopqrstuvwxyz0123456789_") != entry->u.string.length) {
                fail("screen_tiers", "manifest", "invalid, duplicate or unordered scenario name");
                break;
            }
            previous = name;
            char path[4096];
            int length = snprintf(path, sizeof(path), "%s/screen-tiers/%s/%s.json", fixtures, kind, name);
            JValue *doc = length > 0 && (size_t)length < sizeof(path) ? load_json(path) : NULL;
            if (!jstr(jget(doc, "name")) || !jequal(jget(doc, "name"), entry) || !replay_tier_case(project, doc)) {
                fail(kind, name, "missing scenario, incorrect reply or missed negative control");
            } else {
                ++matched;
            }
            jfree(doc);
        }
        check_display_errors(project, kind);
        PersonaCoreBytes bad = project(NULL, 1);
        if (bad.data || bad.length || bad.capacity) fail(kind, "null", "accepted null with nonzero length");
        persona_core_bytes_free(bad);
        if (project == persona_core_project_screen_tier_signals)
            expect_empty(project, kind, "nested_answer", "{\"steps\":[{\"take\":{\"now\":0},\"expected\":null}]}");
        printf("c-abi: screen_tiers/%s %zu/%zu full scenarios\n", kind, matched, suites[s].count);
    }
    jfree(manifest);
}

static void check_meeting_capabilities(const char *fixtures, const char *manifest_path) {
    static const struct {
        const char *kind, *directory, *control;
        size_t count;
        Projection project;
    } suites[] = {
        {"meeting_echo", "meeting-echo", "echo", 25, persona_core_project_meeting_echo},
        {"meeting_transcription_problems", "meeting-transcription-problems", "kind", 9,
         persona_core_project_meeting_transcription_problems},
        {"capability_matrix", "capability-matrix", "state", 6, persona_core_project_capability_matrix},
    };
    const size_t count = sizeof(suites) / sizeof(*suites);
    JValue *manifest = load_json(manifest_path);
    /* Several other slots also contain three suites. Require exactly these keys, not just the count. */
    if (!manifest || manifest->kind != J_OBJECT || jcount(manifest) != count ||
        !jget(manifest, "meeting_echo") || !jget(manifest, "meeting_transcription_problems") ||
        !jget(manifest, "capability_matrix")) {
        fail("meeting_capabilities", "manifest", "wrong suite set");
        jfree(manifest);
        return;
    }
    for (size_t s = 0; s < count; ++s) {
        const char *kind = suites[s].kind;
        Projection project = suites[s].project;
        char path[4096];
        snprintf(path, sizeof(path), "%s/%s/cases.json", fixtures, suites[s].directory);
        JValue *doc = load_json(path);
        const JValue *cases = jget(doc, "cases"), *names = jget(manifest, kind);
        long version = 0;
        if (!jint(jget(doc, "version"), &version) || version != 1 ||
            !ordered_manifest_matches(cases, names, suites[s].count)) {
            fail(kind, "manifest", "version, names or order differ");
            jfree(doc);
            continue;
        }
        reject_swapped_names(kind, "manifest", cases, names);
        size_t matched = 0;
        for (size_t i = 0; i < suites[s].count; ++i) {
            const JValue *row = jat(cases, i);
            const char *name = jstr(jat(names, i));
            /* A job supplies only its extension code. Only the two phone-only rows supply a problem. */
            int problems = project == persona_core_project_meeting_transcription_problems;
            const char *const source[] = {jget(row, "extension_code") ? "extension_code" : "problem", NULL};
            const char *const result[] = {"problem", "kind", NULL};
            JValue *request = problems ? pick_fields(row, source) : jclone(jget(row, "input"));
            JValue *want = problems ? pick_fields(row, result) : jclone(jget(row, "expected"));
            JValue *got = project_case(project, request);
            if (!got || !want || !jequal(got, want)) {
                fail(kind, name, "complete result differs");
            } else {
                ++matched;
                if (!jset(want, suites[s].control, jnumber(-1)) || jequal(got, want))
                    fail(kind, name, "changed expectation not detected");
            }
            jfree(got);
            jfree(request);
            jfree(want);
        }
        check_display_errors(project, kind);
        PersonaCoreBytes bad = project(NULL, 1);
        if (bad.data || bad.length || bad.capacity) fail(kind, "null", "accepted null with nonzero length");
        persona_core_bytes_free(bad);
        printf("c-abi: %s %zu/%zu complete results; swapped names, null and malformed input checked\n",
               kind, matched, suites[s].count);
        jfree(doc);
    }
    jfree(manifest);
}

static void check_snapshot_limits(Projection project, const char *kind, const JValue *request) {
    check_display_errors(project, kind);
    PersonaCoreBytes bad = project(NULL, 1);
    if (bad.data || bad.length || bad.capacity) fail(kind, "null", "accepted a null pointer");
    persona_core_bytes_free(bad);
    const size_t limit = 512 * 1024;
    Buffer input = {0};
    write_json(&input, request, 0);
    while (!input.failed && input.length <= limit) buf_str(&input, "                ");
    if (input.failed) {
        fail(kind, "limit", "cannot build padded request");
    } else {
        PersonaCoreBytes ok = project((const uint8_t *)input.data, limit);
        if (!ok.data || !ok.length || ok.capacity < ok.length) fail(kind, "limit", "refused at limit");
        persona_core_bytes_free(ok);
        bad = project((const uint8_t *)input.data, limit + 1);
        if (bad.data || bad.length || bad.capacity) fail(kind, "limit", "accepted over limit");
        persona_core_bytes_free(bad);
    }
    buf_free(&input);
}

static void check_alignment_highlights_push(const char *fixtures, const char *manifest_path) {
    static const struct {
        const char *kind, *file;
        size_t count;
        Projection project;
    } suites[] = {
        {"speakers_align", "speakers-align/cases.json", 23, persona_core_project_speakers_align},
        {"agent_highlights", "agent-highlights/ranking.json", 4, persona_core_project_agent_highlights},
        {"todo_push", "todo-push/todo_decide_push.json", 8, persona_core_project_todo_push},
    };
    JValue *manifest = load_json(manifest_path);
    if (!manifest || manifest->kind != J_OBJECT || jcount(manifest) != 3 || !jget(manifest, "speakers_align") ||
        !jget(manifest, "agent_highlights") || !jget(manifest, "todo_push")) {
        fail("alignment_highlights_push", "manifest", "wrong suite set");
        jfree(manifest);
        return;
    }
    for (size_t s = 0; s < sizeof(suites) / sizeof(*suites); ++s) {
        const char *kind = suites[s].kind;
        Projection project = suites[s].project;
        char path[4096];
        snprintf(path, sizeof(path), "%s/%s", fixtures, suites[s].file);
        JValue *doc = load_json(path);
        const JValue *rows = jget(doc, "cases"), *names = jget(manifest, kind);
        long version = 0;
        if (!jint(jget(doc, "version"), &version) || version != 1 || !ordered_manifest_matches(rows, names, suites[s].count)) {
            fail(kind, "manifest", "wrong version or reordered cases");
            jfree(doc);
            continue;
        }
        reject_swapped_names(kind, "manifest", rows, names);
        size_t matched = 0;
        for (size_t i = 0; i < jcount(rows); ++i) {
            const JValue *row = jat(rows, i), *input = jget(row, "input"), *want = jget(row, "expected");
            const char *name = jstr(jat(names, i));
            JValue *request = NULL;
            if (project == persona_core_project_speakers_align) {
                request = jnew(J_OBJECT);
                if (!jset(request, "operation", jclone(jget(row, "kind"))) || !jset(request, "input", jclone(input)))
                    fail(kind, name, "cannot construct tagged request");
                input = request;
            }
            if (!i) check_snapshot_limits(project, kind, input);
            JValue *actual = project_case(project, input);
            if (!projection_close(actual, want)) fail(kind, name, "complete result differs");
            else ++matched;
            JValue *wrong = jclone(want);
            if (!jset(wrong, "unexpected", jbool_value(1)) || projection_close(actual, wrong))
                fail(kind, name, "changed expectation not detected");
            jfree(wrong);
            jfree(actual);
            jfree(request);
        }
        if (matched != suites[s].count) fail(kind, "manifest", "incomplete replay");
        printf("c-abi: %s %zu/%zu complete results; verified input limits and manifest order\n", kind, matched, suites[s].count);
        jfree(doc);
    }
    jfree(manifest);
}

/* Expand only the fixture's compact strings. The public reader never sees a repeat count or an answer. */
static JValue *lookup_expand(const JValue *v) {
    if (!v) return NULL;
    if (v->kind == J_OBJECT && jget(v, "repeat")) {
        const JValue *prefix = jget(v, "prefix"), *unit = jget(v, "repeat");
        long count;
        if (jcount(v) != 3 || !jstr(prefix) || !jstr(unit) || !jint(jget(v, "count"), &count) ||
            count < 0 || count > 1536 || prefix->u.string.length > 1536 || unit->u.string.length > 12) return NULL;
        Buffer text = {0};
        buf_put(&text, jstr(prefix), prefix->u.string.length);
        for (long i = 0; i < count; ++i) buf_put(&text, jstr(unit), unit->u.string.length);
        JValue *out = text.failed ? NULL : jnew(J_STRING);
        if (!out) { buf_free(&text); return NULL; }
        out->u.string.text = text.data;
        out->u.string.length = text.length;
        return out;
    }
    if (v->kind != J_ARRAY && v->kind != J_OBJECT) return jclone(v);
    JValue *out = jnew(v->kind);
    for (size_t i = 0; i < jcount(v); ++i) {
        if (v->kind == J_ARRAY) {
            jpush(out, lookup_expand(jat(v, i)));
        } else {
            const JMember *member = &v->u.object.members[i];
            jset(out, member->key, lookup_expand(member->value));
        }
        if (jcount(out) != i + 1) { jfree(out); return NULL; }
    }
    return out;
}

static void check_lookup_background_presets(const char *fixtures, const char *manifest_path) {
    static const struct {
        const char *suite, *file, *section, *operation;
        size_t count;
        Projection project;
    } suites[] = {
        {"people_lookup_bounds", "people-lookup-bounds", "parse_href_cases", "parse_href", 17,
         persona_core_project_people_lookup_bounds},
        {"people_lookup_bounds", "people-lookup-bounds", "client_wire_cases", "client_wire", 6,
         persona_core_project_people_lookup_bounds},
        {"people_lookup_bounds", "people-lookup-bounds", "provider_wire_cases", "provider_wire", 7,
         persona_core_project_people_lookup_bounds},
        {"main_chat_background", "main-chat-background", "cases", NULL, 46, persona_core_project_main_chat_background},
        {"onboard_presets", "onboard-presets", "cases", NULL, 7, persona_core_project_onboard_presets},
    };
    JValue *manifest = load_json(manifest_path);
    const JValue *lookup = jget(manifest, "people_lookup_bounds");
    if (!manifest || manifest->kind != J_OBJECT || jcount(manifest) != 3 || !lookup ||
        !jget(manifest, "main_chat_background") || !jget(manifest, "onboard_presets") ||
        lookup->kind != J_OBJECT || jcount(lookup) != 3 || !jget(lookup, "parse_href") ||
        !jget(lookup, "client_wire") || !jget(lookup, "provider_wire")) {
        fail("lookup_background_presets", "manifest", "wrong suite set");
        jfree(manifest);
        return;
    }
    for (size_t s = 0; s < sizeof(suites) / sizeof(*suites); ++s) {
        const char *suite = suites[s].suite, *op = suites[s].operation;
        Projection project = suites[s].project;
        char path[4096];
        snprintf(path, sizeof(path), "%s/%s/cases.json", fixtures, suites[s].file);
        JValue *doc = load_json(path);
        const JValue *cases = jget(doc, suites[s].section);
        const JValue *names = op ? jget(lookup, op) : jget(manifest, suite);
        long version = 0;
        if ((project != persona_core_project_main_chat_background &&
             (!jint(jget(doc, "version"), &version) || version != 1)) ||
            !ordered_manifest_matches(cases, names, suites[s].count)) {
            fail(suite, "manifest", "version, names or order differ");
            jfree(doc);
            continue;
        }
        reject_swapped_names(suite, "manifest", cases, names);
        size_t matched = 0;
        for (size_t i = 0; i < suites[s].count; ++i) {
            const JValue *row = jat(cases, i);
            const char *name = jstr(jat(names, i));
            JValue *input, *want;
            if (op) {
                input = jnew(J_OBJECT);
                jset(input, "operation", jstring(op));
                jset(input, "input", lookup_expand(jget(row, "input")));
                want = lookup_expand(jget(row, "expected"));
            } else if (project == persona_core_project_main_chat_background) {
                input = jclone(jget(row, "evidence"));
                want = jclone(jget(row, "expect"));
            } else {
                const char *const fields[] = {"preset", "enabled", "before", "request_changes", NULL};
                input = pick_fields(row, fields);
                const JValue *error = jget(row, "expected_error");
                want = jnew(J_OBJECT);
                jset(want, error ? "error" : "changes", jclone(error ? error : jget(row, "expected")));
            }
            if (!i) check_snapshot_limits(project, suite, input);
            JValue *got = project_case(project, input);
            if (!got || !want || !jequal(got, want)) {
                fail(suite, name, "complete result differs");
            } else {
                ++matched;
                /* Mutate a real answer field, including false, empty and null outcomes. */
                if (want->kind == J_OBJECT && jcount(want)) {
                    if (!jset(want, want->u.object.members[0].key, jnumber(-1)))
                        fail(suite, name, "could not mutate expectation");
                } else {
                    jfree(want);
                    want = jstring("wrong category or href");
                }
                if (!want || jequal(got, want)) fail(suite, name, "wrong expectation not detected");
            }
            jfree(got);
            jfree(want);
            jfree(input);
        }
        printf("c-abi: %s/%s %zu/%zu complete results; swapped names, null and malformed input checked\n",
               suite, suites[s].section, matched, suites[s].count);
        jfree(doc);
    }
    jfree(manifest);
}

static void check_handoff(const char *fixtures, const char *manifest_path) {
    static const struct {
        const char *kind, *folder;
        size_t count;
        Projection project;
    } suites[] = {
        {"preview_handoff", "preview-handoff", 36, persona_core_project_preview_handoff},
        {"plan_continuation", "plan-continuation", 37, persona_core_project_plan_continuation},
        {"persona_cards", "persona-cards", 4, persona_core_project_persona_cards},
    };
    JValue *manifest = load_json(manifest_path);
    if (!manifest || manifest->kind != J_OBJECT || jcount(manifest) != 3 || !jget(manifest, "preview_handoff") ||
        !jget(manifest, "plan_continuation") || !jget(manifest, "persona_cards")) {
        fail("handoff", "manifest", "wrong suite set");
        jfree(manifest);
        return;
    }
    for (size_t s = 0; s < sizeof(suites) / sizeof(*suites); ++s) {
        const char *kind = suites[s].kind;
        Projection project = suites[s].project;
        char path[4096];
        snprintf(path, sizeof(path), "%s/%s/cases.json", fixtures, suites[s].folder);
        JValue *doc = load_json(path);
        const JValue *rows = jget(doc, "cases"), *names = jget(manifest, kind);
        const JValue *conversation = jget(doc, "conversation");
        long version = 0;
        int plans = project == persona_core_project_plan_continuation;
        int valid = plans ? jstr(conversation) && *jstr(conversation) : jint(jget(doc, "version"), &version) && version == 1;
        if (!valid || !ordered_manifest_matches(rows, names, suites[s].count)) {
            fail(kind, "manifest", "invalid fixture or reordered cases");
            jfree(doc);
            continue;
        }
        reject_swapped_names(kind, "manifest", rows, names);
        size_t matched = 0;
        for (size_t i = 0; i < jcount(rows); ++i) {
            const JValue *row = jat(rows, i), *input = jget(row, "input"), *want = jget(row, "expected");
            const char *name = jstr(jat(names, i));
            JValue *request = NULL;
            if (plans) {
                request = jnew(J_OBJECT);
                if (!jset(request, "conversation", jclone(conversation)) || !jset(request, "plans", jclone(jget(row, "plans"))) ||
                    !jset(request, "todos", jclone(jget(row, "todos")))) fail(kind, name, "cannot build request");
                input = request;
            }
            if (!i) check_snapshot_limits(project, kind, input);
            JValue *actual = project_case(project, input);
            if (!actual || !want || !jequal(actual, want)) fail(kind, name, "complete result differs");
            else ++matched;
            JValue *wrong = jclone(want);
            if (!jset(wrong, "unexpected", jbool_value(1)) || jequal(actual, wrong))
                fail(kind, name, "changed expectation not detected");
            jfree(wrong);
            jfree(actual);
            jfree(request);
        }
        if (matched != suites[s].count) fail(kind, "manifest", "incomplete replay");
        printf("c-abi: %s %zu/%zu complete results; verified input limits and manifest order\n", kind, matched, suites[s].count);
        jfree(doc);
    }
    jfree(manifest);
}

static void check_halfclose_handoff_plan(const char *fixtures, const char *manifest_path) {
    static const struct {
        const char *kind, *file, *section, *operation;
        size_t count;
        Projection project;
    } suites[] = {
        {"port_halfclose", "port-halfclose/control_frames.json", "control_cases", "control", 20,
         persona_core_project_port_halfclose},
        {"port_halfclose", "port-halfclose/control_frames.json", "sequence_cases", "sequence", 5,
         persona_core_project_port_halfclose},
        {"handoff_todo_sync", "handoff-todo-sync/cases.json", "cases", NULL, 11, persona_core_project_handoff_todo_sync},
        {"plan_snapshot", "plan-snapshot/cases.json", "cases", NULL, 7, persona_core_project_plan_snapshot},
    };
    JValue *manifest = load_json(manifest_path);
    const JValue *port = jget(manifest, "port_halfclose");
    if (jcount(manifest) != 3 || !port || !jget(manifest, "handoff_todo_sync") || !jget(manifest, "plan_snapshot") ||
        jcount(port) != 2 || !jget(port, "control") || !jget(port, "sequence")) {
        fail("halfclose_handoff_plan", "manifest", "wrong suite set");
        jfree(manifest);
        return;
    }
    for (size_t s = 0; s < sizeof(suites) / sizeof(*suites); ++s) {
        const char *kind = suites[s].kind, *op = suites[s].operation;
        Projection project = suites[s].project;
        char path[4096];
        snprintf(path, sizeof(path), "%s/%s", fixtures, suites[s].file);
        JValue *doc = load_json(path);
        const JValue *cases = jget(doc, suites[s].section), *names = op ? jget(port, op) : jget(manifest, kind);
        long value = 0;
        int grace = project == persona_core_project_handoff_todo_sync;
        if (!jint(jget(doc, grace ? "grace_ms" : "version"), &value) || value != (grace ? 2000 : 1) ||
            (op && (!jint(jget(doc, "max_bytes"), &value) || value != 256)) ||
            !ordered_manifest_matches(cases, names, suites[s].count)) {
            fail(kind, "manifest", "constants, names or order differ");
            jfree(doc);
            continue;
        }
        reject_swapped_names(kind, suites[s].section, cases, names);
        size_t matched = 0;
        for (size_t i = 0; i < suites[s].count; ++i) {
            const JValue *row = jat(cases, i), *input = jget(row, "input"), *want = jget(row, "expected");
            const char *name = jstr(jat(names, i));
            JValue *request = NULL;
            if (op) {
                request = jnew(J_OBJECT);
                if (!jset(request, "operation", jstring(op)) ||
                    !jset(request, "input", jclone(!strcmp(op, "sequence") ? jget(row, "frames") : input))) {
                    fail(kind, name, "cannot construct frame request");
                    jfree(request);
                    continue;
                }
                input = request;
            }
            if (!input || !want || want->kind != J_OBJECT) {
                fail(kind, name, "missing input or answer");
                jfree(request);
                continue;
            }
            if (!i) check_snapshot_limits(project, kind, input);
            JValue *got = project_case(project, input);
            if (!got || !jequal(got, want)) {
                fail(kind, name, "complete result differs");
            } else {
                ++matched;
                JValue *wrong = jclone(want);
                if (!jset(wrong, "unexpected", jbool_value(1)) || jequal(got, wrong))
                    fail(kind, name, "wrong expectation not detected");
                jfree(wrong);
            }
            jfree(got);
            jfree(request);
        }
        if (matched != suites[s].count) fail(kind, "manifest", "incomplete replay");
        printf("c-abi: %s/%s %zu/%zu complete results; swapped names, null and malformed input checked\n",
               kind, suites[s].section, matched, suites[s].count);
        jfree(doc);
    }
    jfree(manifest);
}

/* Takes ownership of input. The independently sourced result stays outside the request. */
static JValue *repository_request(const char *operation, JValue *input) {
    JValue *request = jnew(J_OBJECT);
    if (!jset(request, "input", input) || !jset(request, "operation", jstring(operation))) {
        jfree(request);
        return NULL;
    }
    return request;
}

static void repository_contract_case(const char *operation, JValue *input, JValue *expected) {
    JValue *request = repository_request(operation, input);
    JValue *actual = project_case(persona_core_project_task_repositories, request);
    if (!actual || !expected || !jequal(actual, expected)) fail("task_repositories", operation, "contract differs");
    jfree(actual);
    jfree(expected);
    jfree(request);
}

static void check_repository_contract(const char *fixtures) {
    char path[4096];
    snprintf(path, sizeof(path), "%s/task-repositories/contract.json", fixtures);
    JValue *doc = load_json(path);
    const JValue *aliases = jget(doc, "aliases"), *refs = jget(doc, "refs");
    long version = 0;
    if (!jint(jget(doc, "schema_version"), &version) || version != 1 || jcount(refs) != 5 ||
        jcount(jget(aliases, "valid")) != 4 || jcount(jget(aliases, "invalid")) != 9) {
        fail("task_repositories", "contract", "wrong version, alias or ref count");
        jfree(doc);
        return;
    }
    for (int valid = 0; valid <= 1; ++valid) {
        const JValue *names = jget(aliases, valid ? "valid" : "invalid");
        for (size_t i = 0; i < jcount(names); ++i) {
            JValue *query = jnew(J_OBJECT);
            jset(query, "alias", jclone(jat(names, i)));
            repository_contract_case("alias", query, jbool_value(valid));
        }
    }
    for (size_t i = 0; i < jcount(refs); ++i) repository_contract_case("ref", jclone(jat(refs, i)), jclone(jat(refs, i)));
    const struct { const char *layout, *alias; long count; const char *path; } layouts[] = {
        {"root", "", 1, "."}, {"root", "", 2, NULL}, {"container", "web", 1, "web"}, {"container", "", 1, NULL},
        {"container", "web", 0, NULL},
    };
    for (size_t i = 0; i < sizeof(layouts) / sizeof(*layouts); ++i) {
        JValue *query = jnew(J_OBJECT);
        jset(query, "layout", jstring(layouts[i].layout));
        jset(query, "count", jnumber(layouts[i].count));
        jset(query, "alias", jstring(layouts[i].alias));
        if (layouts[i].count == 0) repository_contract_case("draft_layout", jclone(query), jstring("web"));
        repository_contract_case("layout", query, layouts[i].path ? jstring(layouts[i].path) : jnew(J_NULL));
    }
    const char *const origin[] = {"provider", "instance_url", "path", "canonical_url", NULL};
    const JValue *entries = jget(jget(doc, "catalog"), "repositories");
    if (jcount(entries) != 2) fail("task_repositories", "catalog", "expected two identities");
    for (size_t i = 0; i < jcount(entries); ++i) {
        const JValue *entry = jat(entries, i);
        JValue *query = jnew(J_OBJECT);
        jset(query, "provider", jclone(jget(entry, "provider")));
        jset(query, "repository_url", jclone(jget(entry, "canonical_url")));
        repository_contract_case("identity", jclone(query), pick_fields(entry, origin));
        repository_contract_case("draft_identity", query, pick_fields(entry, origin));
    }
    const char *const fields[] = {"catalog", "input", "selected", "snapshot_revision", NULL};
    const char *const output[] = {"canonical_snapshot_payload", "snapshot_digest", "snapshot_revision", NULL};
    JValue *selection = pick_fields(doc, fields);
    jset(selection, "manager", jstring("assistant"));
    jset(selection, "todo_id", jstring("todo_example"));
    repository_contract_case("snapshot", selection, pick_fields(doc, output));
    jfree(doc);
}

static void check_task_review(const char *fixtures, const char *manifest_path) {
    static const struct { const char *kind, *file; size_t count; Projection project; } suites[] = {
        {"task_repositories", "task-repositories/link-validation.json", 15, persona_core_project_task_repositories},
        {"question_review", "question-review/review.json", 8, persona_core_project_question_review},
        {"runtime_policy_rotation", "runtime-policy-rotation/cases.json", 9, persona_core_project_runtime_policy_rotation},
    };
    JValue *manifest = load_json(manifest_path);
    if (!manifest || manifest->kind != J_OBJECT || jcount(manifest) != 3 || !jget(manifest, "task_repositories") ||
        !jget(manifest, "question_review") || !jget(manifest, "runtime_policy_rotation")) {
        fail("task_review", "manifest", "wrong suite set");
        jfree(manifest);
        return;
    }
    check_repository_contract(fixtures);
    for (size_t s = 0; s < sizeof(suites) / sizeof(*suites); ++s) {
        const char *kind = suites[s].kind;
        Projection project = suites[s].project;
        char path[4096];
        snprintf(path, sizeof(path), "%s/%s", fixtures, suites[s].file);
        JValue *doc = load_json(path);
        const JValue *rows = project == persona_core_project_task_repositories ? doc : jget(doc, "cases");
        const JValue *names = jget(manifest, kind);
        long version = 0;
        if (!ordered_manifest_matches(rows, names, suites[s].count) || (project == persona_core_project_question_review &&
            (!jint(jget(doc, "schema_version"), &version) || version != 1))) {
            fail(kind, "manifest", "invalid fixture or reordered cases");
            jfree(doc);
            continue;
        }
        reject_swapped_names(kind, "manifest", rows, names);
        size_t matched = 0;
        for (size_t i = 0; i < jcount(rows); ++i) {
            const JValue *row = jat(rows, i);
            const char *name = jstr(jat(names, i));
            JValue *request, *want;
            if (project == persona_core_project_task_repositories) {
                const char *const keys[] = {"provider", "repository_url", "links", NULL};
                int valid = 0;
                request = repository_request("links", pick_fields(row, keys));
                want = jnew(J_OBJECT);
                if (!jbool(jget(row, "valid"), &valid) || !jset(want, "valid", jbool_value(valid)) ||
                    !jset(want, valid ? "links" : "error", jclone(jget(row, valid ? "expected" : "error"))))
                    fail(kind, name, "invalid link expectation");
                repository_contract_case("draft", pick_fields(row, keys), jclone(want));
            } else if (project == persona_core_project_runtime_policy_rotation) {
                const char *const keys[] = {"running", "sending", NULL};
                const char *const output[] = {"running_text", "sending_text", "rotates", NULL};
                request = pick_fields(row, keys);
                JValue *caps = jnew(J_OBJECT);
                jset(caps, "supervision_policy_rotates", jbool_value(1));
                jset(request, "caps", caps);
                jset(request, "assistant", jbool_value(1));
                jset(request, "carries_policy", jbool_value(1));
                want = pick_fields(row, output);
            } else {
                request = jclone(jget(row, "input"));
                want = jclone(jget(row, "expected"));
            }
            if (!i && request) check_snapshot_limits(project, kind, request);
            JValue *actual = project_case(project, request);
            if (!actual || !want || !jequal(actual, want)) {
                fail(kind, name, "complete result differs");
            } else {
                ++matched;
                if (!jset(want, "unexpected", jbool_value(1)) || jequal(actual, want)) fail(kind, name, "wrong result accepted");
            }
            jfree(actual);
            jfree(want);
            jfree(request);
        }
        if (matched != suites[s].count) fail(kind, "manifest", "incomplete replay");
        printf("c-abi: %s %zu/%zu complete results; verified manifest order, null, malformed and oversized inputs\n",
               kind, matched, suites[s].count);
        jfree(doc);
    }
    jfree(manifest);
}

int main(int argc, char **argv) {
    if (argc != 37) {
        fprintf(stderr, "usage: c_abi_smoke <spec/fixtures directory> <entries manifest> <session search manifest> "
                        "<inbox manifest> <triage manifest> <sidebar chats manifest> <chat search manifest> "
                        "<fold summary manifest> <deep links manifest> <side fold manifest> <card actions manifest> "
                        "<background fold manifest> <link and title manifest> <counts manifest> <tool names manifest> "
                        "<reply language and look colors manifest> <injected and star manifest> "
                        "<sidebar and usage manifest> <message cases> <message manifest> "
                        "<to-do counts, preference scope and file types manifest> <rewind edit manifest> "
                        "<graph layout, minutes wait and prompt cache manifest> <agent summaries manifest> "
                        "<session, provider and Inbox sources manifest> <chat projections manifest> "
                        "<due, decay and scroll manifest> <approval and frame manifest> "
                        "<to-do writes, comments and map tiles manifest> <screen tier manifest> "
                        "<meeting and capability manifest> "
                        "<alignment, highlights and push manifest> <lookup, background and presets manifest> "
                        "<handoff manifest> <half-close, handoff and plan manifest> <task review manifest>\n");
        return 2;
    }
    /* Fail closed: every fixture this client replays must exist and parse before any comparison runs. */
    static const char *const required[] = {
        "sort/filters.json", "sort/held.json", "stream-chunks/split.json", "answer/questions.json", "answer/recommended.json",
        "lines/ios/differences.json", "lines/folds.json", "lines/frozen.json", "lines/layout.json",
        "lines/queued.json", "lines/rebuild.json", "lines/structure.json", "lines/tasks.json",
        "lines/wakes.json", "lines/work.json", "wire-envelope/frames.json",
        "triage/triage.json", "triage/groups.json", "triage/related.json",
        "entries/cases.json", "entries/tray/cases.json", "session-search/cases.json", "session-search/web-compat.json",
        "chat-search/cases.json",
        "inbox/item_state.json", "inbox/hub_order.json", "inbox/sections.json", "inbox/filters.json", "inbox/agents.json",
        "inbox/ties.json", "inbox/status.json", "inbox/bar.json", "inbox/bar_landing.json", "inbox/bar_search.json",
        "sidebar-chats/cases.json", "fold-changes/cases.json", "fold-sources/cases.json", "deep-links/cases.json", "deep-links/owner-paths.json",
        "side-fold/cases.json",
        "card-actions/cases.json", "card-actions/leader-and-review.json",
        "background-fold/cases.json",
        "link-routing/url-classification.json", "permission-title/cases.json",
        "injected/cases.json", "injected/split/lost_tasks.json", "star-prompt/cases.json",
        "model-names/names.json", "file-kinds/kinds.json",
        "counts/views.json", "token-count/cases.json",
        "tool-names/cases.json", "reply-language/cases.json", "look-colors/cases.json",
        "navigation/sidebar-default-hidden.json", "navigation/sidebar-page-aliases.json",
        "usage-windows/visibility.json", "agent-names/names.json",
        "todo-counts/todo_counts.json", "pref-scope/cases.json",
        "rewind-edit/eligibility.json", "rewind-edit/rewind_points.json", "rewind-edit/branch_view.json",
        "graph-layout/cases.json", "minutes-wait/cases.json", "prompt-cache/cases.json",
        "due-groups/cases.json", "attention-decay/cases.json", "attention-decay-policy/cases.json", "screen-input/records.json",
        "needs-you/cases.json", "recents/recent_conversations.json", "recents/recent_setups.json",
        "sync-driver/event_cursor.json", "sync-driver/lifecycle.json", "sync-driver/reconnect_backoff.json",
        "agent-bots/rows.json", "agent-bots/order.json", "agent-bots/chats.json", "attention/cases.json",
        "session-info/cases.json", "provider-import-link/cases.json", "inbox-sources/presence.json", "inbox-sources/options.json",
        "bot-sessions/cases.json", "passed-up-cards/cases.json", "chat-export/cases.json",
        "approval/ios_current.json", "approval/unified.json", "screen-link/messages.json", "screen-video/messages.json",
        "todo-writes/outcomes.json", "comments/cases.json", "map-tiles/descriptors.json", "map-tiles/gcj02.json",
        "meeting-echo/cases.json", "meeting-transcription-problems/cases.json", "capability-matrix/cases.json",
        "speakers-align/cases.json", "agent-highlights/ranking.json", "todo-push/todo_decide_push.json",
        "people-lookup-bounds/cases.json", "main-chat-background/cases.json", "onboard-presets/cases.json",
        "preview-handoff/cases.json", "plan-continuation/cases.json", "persona-cards/cases.json",
        "port-halfclose/control_frames.json", "handoff-todo-sync/cases.json", "plan-snapshot/cases.json",
        "task-repositories/link-validation.json", "task-repositories/contract.json",
        "question-review/review.json", "runtime-policy-rotation/cases.json",
    };
    for (size_t i = 0; i < sizeof(required) / sizeof(required[0]); i++) {
        char path[4096];
        snprintf(path, sizeof(path), "%s/%s", argv[1], required[i]);
        JValue *doc = load_json(path);
        if (!doc) {
            fprintf(stderr, "c-abi-smoke: FAIL missing or unparseable fixture %s\n", path);
            return 2;
        }
        jfree(doc);
    }
    check_sort(argv[1]);
    check_needs_you(argv[1]);
    check_entries(argv[1], argv[2]);
    check_triage(argv[1], argv[5]);
    check_session_search(argv[1], argv[3]);
    check_search_web_compat(argv[1]);
    check_chat_search(argv[1], argv[7]);
    check_inbox(argv[1], argv[4]);
    check_sidebar_chats(argv[1], argv[6]);
    JValue *fold_names = load_json(argv[8]);
    if (jcount(fold_names) != 2) fail("fold", "manifest", "expected two suites");
    check_fold_summary(argv[1], fold_names, "fold-changes", "changes", 13, persona_core_project_fold_changes);
    check_fold_summary(argv[1], fold_names, "fold-sources", "sources", 11, persona_core_project_fold_sources);
    jfree(fold_names);
    check_deep_links(argv[1], argv[9]);
    check_side_fold(argv[1], argv[10]);
    check_owner_paths(argv[1]);
    check_card_actions(argv[1], argv[11]);
    check_background_fold(argv[1], argv[12]);
    check_link_and_title(argv[1], argv[13]);
    check_model_names(argv[1]);
    check_file_kinds(argv[1]);
    check_counts(argv[1], argv[14]);
    check_tool_names(argv[1], argv[15]);
    check_reply_and_color(argv[1], argv[16]);
    check_injected_and_star(argv[1], argv[17]);
    check_sidebar_usage(argv[1], argv[18]);
    check_messages(argv[19], argv[20]);
    check_counts_scope_types(argv[1], argv[21]);
    check_rewind_edit(argv[1], argv[22]);
    check_layout_wait_cache(argv[1], argv[23]);
    check_agent_summaries(argv[1], argv[24]);
    check_session_provider_inbox(argv[25]);
    check_chat_projections(argv[1], argv[26]);
    check_due_decay_scroll(argv[27]);
    check_approval_screen(argv[1], argv[28]);
    check_todo_comments_map(argv[29]);
    check_screen_tiers(argv[1], argv[30]);
    check_meeting_capabilities(argv[1], argv[31]);
    check_alignment_highlights_push(argv[1], argv[32]);
    check_lookup_background_presets(argv[1], argv[33]);
    check_handoff(argv[1], argv[34]);
    check_halfclose_handoff_plan(argv[1], argv[35]);
    check_task_review(argv[1], argv[36]);
    check_stream(argv[1]);
    check_stream_repair();
    check_plain_open_fence();
    check_plain_open_fence_wrong_predicate();
    check_answer_file(argv[1], "questions.json", 0, 15);
    check_answer_file(argv[1], "recommended.json", 1, 9);
    check_answer_boundaries();
    check_turns(argv[1]);
    check_task_index(argv[1]);
    check_transport_envelope(argv[1]);
    check_viewed_images(argv[1]);
    check_recents(argv[1]);
    check_sync(argv[1]);
    check_storage();
    if (failures) {
        fprintf(stderr, "c-abi-smoke: FAIL %d check(s)\n", failures);
        return 1;
    }
    puts("c-abi-smoke: ok independently compiled C client; sort empty+9 held, needs_you 18, entries 64+13, triage 75+14+3, session-search 32+2 Web, chat-search 20, inbox 65, sidebar-chats 39, fold changes 13, fold sources 11, deep-links 28+4+78+12, side-fold 15, card-actions 33+4, background-fold 20, link-routing 50, permission-title 16, model-names 164, file-kinds 426, counts-views 14, token-count 26, tool-names 81, reply-language 22, look-colors 5, injected 18, star-prompt 13, todo-counts 11, pref-scope 9, file-types 2+8 extensions, agent-bots 8+2+3, attention 6, answer 15+9, stream 21, stream_repair 80 complete objects, plain_open_fence 35 complete objects plus negative controls, turns 57 (+overlay), task_index 5+receipt, transport 20 shared-scalar refusals, viewed ordinary+fold, recents 21; malformed inputs and wrong expectations rejected");
    return 0;
}
