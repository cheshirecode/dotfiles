"""Run a doctor probe with a process-group deadline when GNU timeout is unavailable."""

import contextlib
import math
import os
import shutil
import signal
import subprocess
import sys
import time


def main(duration, command):
    timeout = shutil.which("timeout") or shutil.which("gtimeout")
    if timeout:
        os.execv(timeout, [timeout, "--", duration, *command])

    units = {"s": 1, "m": 60, "h": 3600, "d": 86400}
    suffix = duration[-1:]
    number = duration[:-1] if suffix in units else duration
    try:
        seconds = float(number) * units.get(suffix, 1)
        if not seconds >= 0:
            raise ValueError
    except ValueError:
        print(f"invalid timeout duration: {duration!r}", file=sys.stderr)
        return 125

    try:
        process = subprocess.Popen(command, start_new_session=True)
    except OSError as error:
        print(error, file=sys.stderr)
        return 127 if isinstance(error, FileNotFoundError) else 126

    try:
        status = process.wait(timeout=seconds if 0 < seconds < math.inf else None)
    except subprocess.TimeoutExpired:
        with contextlib.suppress(ProcessLookupError, PermissionError):
            os.killpg(process.pid, signal.SIGTERM)
        # Give the probe and its descendants a moment to finish shutdown.
        time.sleep(0.1)
        # macOS can report EPERM for a process group with only zombies.
        with contextlib.suppress(ProcessLookupError, PermissionError):
            os.killpg(process.pid, signal.SIGKILL)
        process.wait()
        return 124
    return status if status >= 0 else 128 - status


if __name__ == "__main__":
    sys.exit(main(sys.argv[1], sys.argv[2:]))
