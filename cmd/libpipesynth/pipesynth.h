/* pipesynth.h: run PipeSynth pipelines from any language with a C interface.
 *
 * Build the library with:
 *   go build -buildmode=c-shared -o libpipesynth.so ./cmd/libpipesynth
 * and use this header, not the one that Go writes beside the library.
 *
 * pipeline_path names a program (.ps or .json), which is compiled on each call,
 * or a compiled script, such as the run.sh of a bundle. A program that uses
 * custom tools must be compiled or bundled first. Pipelines are code: run only
 * ones you trust. Paths inside a pipeline are relative to the current directory.
 *
 * Every function can be called from several threads at once, and blocks until
 * the pipeline ends. After fork(), a child that inherited the library cannot use
 * it and gets an error; load the library in the child instead.
 */
#ifndef PIPESYNTH_H
#define PIPESYNTH_H

#include <stddef.h>
#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

typedef struct {
    int exit_code;     /* 0: success; -1: the pipeline could not run */
    size_t bytes_in;   /* size of the input, even if not all of it was read */
    size_t bytes_out;  /* size of the output; 0 on failure */
    double elapsed_ms; /* time the pipeline ran, without compiling it */
    char *error_msg;   /* NULL on success; free with ps_free_str() */
} ps_result_t;

/* Runs a pipeline from input_path to output_path. A NULL input_path means no
 * input, and a NULL output_path discards the output. The output file is written
 * only if the pipeline succeeds, so it can be the same file as the input. */
ps_result_t ps_run_file(const char *pipeline_path, const char *input_path, const char *output_path);

/* Runs a pipeline on in_len bytes at in_buf, which can be NULL if in_len is 0.
 * On success, *out_buf holds *out_len bytes, followed by a '\0' that is not
 * counted; free it with ps_free_buffer(). On failure, *out_buf is NULL. */
ps_result_t ps_run_buffer(const char *pipeline_path, const uint8_t *in_buf, size_t in_len, uint8_t **out_buf, size_t *out_len);

/* The same, for a program that takes arguments: the files that arg() reads and
 * the values of $1, $2 and so on. args points to n_args strings, and can be NULL
 * if n_args is 0. The pipeline checks each value before it runs, and a value is
 * never run as code; a file argument names any file the process can read. */
ps_result_t ps_run_file_args(const char *pipeline_path, const char *const *args, size_t n_args, const char *input_path, const char *output_path);
ps_result_t ps_run_buffer_args(const char *pipeline_path, const char *const *args, size_t n_args, const uint8_t *in_buf, size_t in_len, uint8_t **out_buf, size_t *out_len);

/* Both accept NULL. */
void ps_free_buffer(uint8_t *buf);
void ps_free_str(char *str);

#ifdef __cplusplus
}
#endif

#endif
