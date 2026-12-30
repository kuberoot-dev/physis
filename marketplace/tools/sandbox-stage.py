#!/usr/bin/env python3
"""Adapts a staged tree to a sandbox without our published images and without a tap.

    sandbox-stage.py <packages directory> <namespace of the artifacts> <URL of the files>

Two things change. The workbench's HelmReleases look for their charts in the
given namespace. The containers that would run our two images run a public
image, and an init container unpacks what ours would add: the programs and the
pages. All else stays as it is published. A replacement that finds nothing is an
error, so the sandbox cannot drift away from the charts without notice.
"""
import pathlib
import re
import sys

BASE = "nginxinc/nginx-unprivileged:1.29-alpine"


def replace(file: pathlib.Path, *pairs: tuple[str, str]) -> None:
    text = file.read_text(encoding="utf-8")
    for old, new in pairs:
        if old not in text:
            sys.exit(f"{file}: no {old!r}")
        text = text.replace(old, new)
    file.write_text(text, encoding="utf-8")


def unpack(archive: str) -> str:
    return f"""        - name: sandbox-files
          image: {BASE}
          command: [/bin/sh, -ec, "wget -qO- {archive} | tar -xz -C /files"]
          resources: {{requests: {{cpu: 10m, memory: 16Mi}}, limits: {{cpu: 100m, memory: 128Mi}}}}
          securityContext:
            allowPrivilegeEscalation: false
            readOnlyRootFilesystem: true
            capabilities: {{drop: [ALL]}}
          volumeMounts:
            - {{name: files, mountPath: /files}}
"""


def plane(file: pathlib.Path, url: str) -> None:
    """Gives every container of our image the programs and the data as mounts."""
    replace(
        file,
        ('{{- $image := .Files.Get "images/plane.tag" | trim | quote }}', f'{{{{- $image := "{BASE}" }}}}'),
        ("      initContainers:\n", "      initContainers:\n" + unpack(f"{url}/plane.tgz")),
        ("        - {name: run, emptyDir: {}}\n", "        - {name: run, emptyDir: {}}\n        - {name: files, emptyDir: {}}\n"),
    )
    mounts = """          volumeMounts:
            - {name: files, mountPath: /usr/local/bin, subPath: bin, readOnly: true}
            - {name: files, mountPath: /usr/share/physis, subPath: share, readOnly: true}
"""
    pattern = re.compile(r"(          image: \{\{ \$image \}\}\n(?:(?!        - name: )[^\n]*\n)*?)          volumeMounts:\n")
    text, count = pattern.subn(lambda m: m[1] + mounts, file.read_text(encoding="utf-8"))
    if count != text.count("image: {{ $image }}"):
        sys.exit(f"{file}: {count} containers of our image have mounts")
    file.write_text(text, encoding="utf-8")


def main() -> None:
    packages, namespace, url = pathlib.Path(sys.argv[1]), sys.argv[2], sys.argv[3]
    replace(packages / "apps/physis-workbench/templates/releases.yaml", ("namespace: cozy-system", f"namespace: {namespace}"))
    plane(packages / "apps/physis/templates/physis.yaml", url)
    for app in ("physis-handbook", "physis-lab"):
        (packages / "apps" / app / "images/site.tag").write_text(BASE + "\n", encoding="utf-8")
        replace(
            packages / "apps" / app / "charts/physis-web/templates/_web.tpl",
            ("      containers:\n", "      initContainers:\n" + unpack(f"{url}/site.tgz") + "      containers:\n"),
            ("- {name: tmp, mountPath: /tmp}", "- {name: tmp, mountPath: /tmp}\n            - {name: files, mountPath: /usr/share/nginx/html, readOnly: true}"),
            ("- {name: tmp, emptyDir: {}}", "- {name: tmp, emptyDir: {}}\n        - {name: files, emptyDir: {}}"),
        )


if __name__ == "__main__":
    main()
