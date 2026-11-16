import os
import resource
import signal
import sys


def _resource_limit(signum, frame):
    from .protocol import RenderError
    raise RenderError("E_RESOURCE")


def _limits():
    for name, requested in [
        (resource.RLIMIT_AS, 512 * 1024 * 1024),
        (resource.RLIMIT_CPU, 18), (resource.RLIMIT_NOFILE, 64),
        (resource.RLIMIT_FSIZE, 10 * 1024 * 1024), (resource.RLIMIT_CORE, 0),
    ]:
        soft, hard = resource.getrlimit(name)
        limit = min(requested, hard) if hard != resource.RLIM_INFINITY else requested
        if soft != resource.RLIM_INFINITY:
            limit = min(limit, soft)
        resource.setrlimit(name, (limit, hard))
    signal.signal(signal.SIGXCPU, _resource_limit)
    signal.signal(signal.SIGALRM, _resource_limit)
    signal.alarm(19)


def main():
    output_fd, error_fd = os.dup(1), os.dup(2)
    with open(os.devnull, "wb") as quiet:
        os.dup2(quiet.fileno(), 1)
        os.dup2(quiet.fileno(), 2)
    try:
        _limits()
        from .protocol import MAX_INPUT, RenderError, decode
        if len(sys.argv) != 1:
            raise RenderError("E_ARGUMENTS")
        snapshot = decode(sys.stdin.buffer.read(MAX_INPUT + 1))
        from .engine import AssetDenied, render
        try:
            data = render(snapshot)
        except AssetDenied:
            raise RenderError("E_ASSET") from None
        from .fidelity import check_fidelity
        check_fidelity(data, snapshot)
        remaining = memoryview(data)
        while remaining:
            remaining = remaining[os.write(output_fd, remaining):]
        return 0
    except BaseException as error:
        from .protocol import RenderError
        allowed = {
            "E_ARGUMENTS", "E_JSON", "E_SCHEMA", "E_INPUT_SIZE", "E_GLYPH",
            "E_ASSET", "E_ENVIRONMENT", "E_PAGE_LIMIT", "E_OUTPUT_SIZE",
            "E_RESOURCE", "E_RENDER",
            "E_TEXT_FIDELITY",
        }
        code = str(error) if isinstance(error, RenderError) else "E_RENDER"
        if isinstance(error, MemoryError):
            code = "E_RESOURCE"
        if code not in allowed:
            code = "E_RENDER"
        os.write(error_fd, (code + "\n").encode("ascii"))
        return 1
    finally:
        signal.alarm(0)
        os.close(output_fd)
        os.close(error_fd)


if __name__ == "__main__":
    sys.exit(main())
