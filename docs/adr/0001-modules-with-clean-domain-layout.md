# 0001. Modules with a clean domain layout

Status: accepted

The task README prescribes `app/<module>/...`. We keep that and add a pure `domain` package inside
each module, with `service`, `controller`/`worker` and `repository` as separate packages.

- The controller lives next to the domain, never inside it.
- The core (`app/condition`, `app/indicator`) uses the standard library only.
- Ports are small interfaces declared by the consumer; no interface exists without a second
  implementation or a test seam.
- `depguard` in `golangci-lint` enforces the imports, so a violation fails `make check`.

Consequence: more packages than a flat layout, but each change has one place and a wrong import
cannot compile or pass the gate.
