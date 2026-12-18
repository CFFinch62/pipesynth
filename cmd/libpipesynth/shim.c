/* The public functions. They stay in C so that they can refuse calls in a
 * forked child, where entering the Go runtime would hang: only the calling
 * thread survives a fork, and Go needs its others. */
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

#include "_cgo_export.h"
#include "pipesynth.h"

static pid_t loaded_by;

__attribute__((constructor)) static void remember_process(void) {
    loaded_by = getpid();
}

static int refuse(ps_result_t *r, const char *pipeline_path, const char *const *args, size_t n_args) {
    const char *msg = NULL;
    if (getpid() != loaded_by)
        msg = "libpipesynth was loaded before fork(); load it in the child process instead";
    else if (pipeline_path == NULL)
        msg = "pipeline_path is NULL";
    else if (args == NULL && n_args > 0)
        msg = "args is NULL, but n_args is not 0";
    if (msg == NULL)
        return 0;
    r->exit_code = -1;
    r->error_msg = strdup(msg);
    return 1;
}

ps_result_t ps_run_file_args(const char *pipeline_path, const char *const *args, size_t n_args, const char *input_path, const char *output_path) {
    ps_result_t r = {0};
    if (!refuse(&r, pipeline_path, args, n_args))
        psGoRunFile((char *)pipeline_path, (char **)args, n_args, (char *)input_path, (char *)output_path, &r);
    return r;
}

ps_result_t ps_run_file(const char *pipeline_path, const char *input_path, const char *output_path) {
    return ps_run_file_args(pipeline_path, NULL, 0, input_path, output_path);
}

ps_result_t ps_run_buffer_args(const char *pipeline_path, const char *const *args, size_t n_args, const uint8_t *in_buf, size_t in_len, uint8_t **out_buf, size_t *out_len) {
    ps_result_t r = {0};
    uint8_t *buf = NULL;
    if (!refuse(&r, pipeline_path, args, n_args))
        psGoRunBuffer((char *)pipeline_path, (char **)args, n_args, (uint8_t *)in_buf, in_len, &buf, &r);
    if (out_buf != NULL)
        *out_buf = buf;
    else
        free(buf);
    if (out_len != NULL)
        *out_len = r.bytes_out;
    return r;
}

ps_result_t ps_run_buffer(const char *pipeline_path, const uint8_t *in_buf, size_t in_len, uint8_t **out_buf, size_t *out_len) {
    return ps_run_buffer_args(pipeline_path, NULL, 0, in_buf, in_len, out_buf, out_len);
}

void ps_free_buffer(uint8_t *buf) {
    free(buf);
}

void ps_free_str(char *str) {
    free(str);
}
