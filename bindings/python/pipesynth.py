"""Run PipeSynth pipelines from Python, through libpipesynth.so or pipesynthd.

    import pipesynth
    top = pipesynth.run("top.ps", b"b\\na\\n")          # bytes in, bytes out
    pipesynth.run_file("top.ps", "in.tsv", "out.tsv")

    with pipesynth.Client() as client:                 # pipesynthd 1=top.ps
        top = client.run(1, b"b\\na\\n")

The library is loaded on first use from $PIPESYNTH_LIB, or else found like any
other shared library. Calls release the GIL, so threads run pipelines in parallel.
A Client runs one request at a time; give each thread its own.
"""

import ctypes
import os
import socket
import struct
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


_REQUEST = struct.Struct(">4sHI")  # magic, pipeline id, payload length
_RESPONSE = struct.Struct(">iI")  # status, body length


class Client:
    """A connection to pipesynthd, by default at $XDG_RUNTIME_DIR/pipesynth.sock."""

    def __init__(self, path=None):
        if path is None:
            runtime = os.environ.get("XDG_RUNTIME_DIR")
            if not runtime:
                raise ValueError("XDG_RUNTIME_DIR is not set; give the socket path")
            path = os.path.join(runtime, "pipesynth.sock")
        self._sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        try:
            self._sock.connect(path)
        except BaseException:
            self._sock.close()
            raise
        self._lock = threading.Lock()

    def run(self, pipeline_id, data=b""):
        """Run the pipeline with this id on bytes and return its output."""
        data = bytes(data)
        if not 0 <= pipeline_id <= 0xFFFF:
            raise ValueError(f"pipeline id {pipeline_id} is not between 0 and 65535")
        if len(data) > 0xFFFFFFFF:
            raise ValueError("input is larger than 4 GiB")
        with self._lock:
            try:
                self._sock.sendall(_REQUEST.pack(b"PSYN", pipeline_id, len(data)))
                self._sock.sendall(data)
            except (BrokenPipeError, ConnectionResetError):
                pass  # the server refused the request; its answer says why
            status, size = _RESPONSE.unpack(self._receive(_RESPONSE.size))
            body = self._receive(size)
        if status != 0:
            raise PipelineError(body.decode("utf-8", "replace"), status)
        return body

    def _receive(self, size):
        buf = bytearray(size)
        view, got = memoryview(buf), 0
        while got < size:
            n = self._sock.recv_into(view[got:])
            if n == 0:
                raise ConnectionError("pipesynthd closed the connection")
            got += n
        return bytes(buf)

    def close(self):
        self._sock.close()

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        self.close()
