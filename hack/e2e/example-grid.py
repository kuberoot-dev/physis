#!/usr/bin/env python3
"""Points a copy of the kuberoot-distro profile at example grid data.

usage: example-grid.py <profile.yaml>

The published distribution fetches live carbon and price data. A test must not
fail because that service is down, so when it is, CI rewrites its own copy of
the profile: a physis-grid service keeps invented data in the directory, and
the scheduler and the agents read it there instead of fetching.
"""
import re
import sys

DIR = "/var/lib/physis/grid"
SERVICE = f"""      - name: physis-grid
        args:
        - /usr/bin/physis-grid
        - --dir={DIR}
        - --source=example
"""

path = sys.argv[1]
text = open(path).read()
readers = text.count("- /usr/bin/physis-agent\n") + text.count("- /usr/bin/physis-scheduler\n")
text, changed = re.subn(rf"--grid-cache={DIR}$", f"--grid-dir={DIR}", text, flags=re.M)
if not readers or changed != readers:
    sys.exit(f"{path}: {readers} services read grid data, {changed} were pointed at the directory")
at = "      - name: physis-scheduler\n"
if text.count(at) != 1:
    sys.exit(f"{path}: expected one physis-scheduler service")
open(path, "w").write(text.replace(at, SERVICE + at))
