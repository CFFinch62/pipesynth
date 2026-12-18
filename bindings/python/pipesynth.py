"""Run PipeSynth pipelines from Python through libpipesynth.so.

    import pipesynth
    top = pipesynth.run("top.ps", b"b\\na\\n")          # bytes in, bytes out
    pipesynth.run_file("top.ps", "in.tsv", "out.tsv")

The library is loaded on first use from $PIPESYNTH_LIB, or else found like any
other shared library. Calls release the GIL, so threads run pipelines in parallel.
"""

import ctypes
import os
import threading
from dataclasses import dataclass


class PipelineError(RuntimeError):
    """The pipeline failed, or could not run (exit_code -1)."""

    def __init__(self, message, exit_code):
        super().__init__(message)
        self.exit_code = exit_code


@dataclass
class Stats:
    bytes_in: int
    bytes_out: int
    elapsed_ms: float


class _Result(ctypes.Structure):
    _fields_ = [
        ("exit_code", ctypes.c_int),
        ("bytes_in", ctypes.c_size_t),
        ("bytes_out", ctypes.c_size_t),
        ("elapsed_ms", ctypes.c_double),
        ("error_msg", ctypes.c_void_p),  # c_char_p would lose the pointer to free
    ]


_lock = threading.Lock()
_lib = None


def _load():
    global _lib
    with _lock:
        if _lib is None:
            lib = ctypes.CDLL(os.environ.get("PIPESYNTH_LIB", "libpipesynth.so"))
            lib.ps_run_file.argtypes = [ctypes.c_char_p] * 3
            lib.ps_run_file.restype = _Result
            lib.ps_run_buffer.argtypes = [
                ctypes.c_char_p, ctypes.c_char_p, ctypes.c_size_t,
                ctypes.POINTER(ctypes.c_void_p), ctypes.POINTER(ctypes.c_size_t),
            ]
            lib.ps_run_buffer.restype = _Result
            lib.ps_free_buffer.argtypes = lib.ps_free_str.argtypes = [ctypes.c_void_p]
            lib.ps_free_buffer.restype = lib.ps_free_str.restype = None
            _lib = lib
    return _lib


def _check(lib, result):
    if result.error_msg:
        message = ctypes.string_at(result.error_msg).decode("utf-8", "replace")
        lib.ps_free_str(result.error_msg)
        raise PipelineError(message, result.exit_code)


def run(pipeline, data=b""):
    """Run a pipeline on bytes and return its output."""
    lib = _load()
    out, size = ctypes.c_void_p(), ctypes.c_size_t()
    data = bytes(data)
    result = lib.ps_run_buffer(os.fsencode(pipeline), data, len(data), ctypes.byref(out), ctypes.byref(size))
    _check(lib, result)
    try:
        return ctypes.string_at(out, size.value)
    finally:
        lib.ps_free_buffer(out)


def run_file(pipeline, input_path=None, output_path=None):
    """Run a pipeline on files. None means no input, or output that is discarded."""
    lib = _load()
    paths = [None if p is None else os.fsencode(p) for p in (input_path, output_path)]
    result = lib.ps_run_file(os.fsencode(pipeline), *paths)
    _check(lib, result)
    return Stats(result.bytes_in, result.bytes_out, result.elapsed_ms)
