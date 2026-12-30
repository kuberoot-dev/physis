# The Cozystack catalog of physis

*Русская версия: [README.ru.md](README.ru.md)*

Cozystack is a platform for building clouds, and its tenants order applications from a catalog. This directory adds physis to it. To install, read [INSTALL.md](../INSTALL.md); this page is for working on the catalog.

| Path | What |
|---|---|
| `repos/physis/packages` | What is published: the charts, the application definitions, and the list of both (`sources/physis.yaml`) |
| `images/` | `physis-plane`, with the programs and the API server, and `physis-site`, with the handbook and the labs |
| `labs/` | The browser labs. `engine/` compiles the project's own packages to WebAssembly |
| `site/` | Makes the handbook from the documents of this repository |
| `index/physis.yaml` | The entry for the community index |
| `tools/` | The commands below |

`make gen` writes the application definitions from each chart's `values.schema.json` and logo. `make check` renders the charts, runs `cozypkg validate`, compares what is written in two places, and breaks each of the checked rules on purpose to see the check fail. It needs Helm, PyYAML and `cozypkg`, which `tools/cozypkg.sh <directory>` downloads.

`labs/build.sh` builds the site into `_site`. The tests in `labs/tests` give each lab wrong answers first and then the right one:

```bash
marketplace/labs/build.sh
cd marketplace/labs/tests && pnpm install && pnpm exec playwright test
```

`tools/sandbox-e2e.sh` installs everything into a tenant of a live Cozystack without connecting the repository. A pod serves the charts and the programs, and `ExternalArtifact` objects in the tenant's namespace announce them. The script orders the workbench, solves a first outcome, removes the workbench and installs the three applications. Its command `check` then tests budgets, constraints, receipts and mandates and runs the conformance suite. Its header lists the variables it needs.

## Release

1. Set the version in `index/physis.yaml` and in `INSTALL.md`; `make check` compares the two.
2. Merge, and push the tag.
3. Run `gh workflow run publish.yml --ref main -f tag=v0.1.0`. It builds the images for amd64 and arm64, and publishes and signs them, the catalog and the charts. It attaches the programs to the release on GitHub.
