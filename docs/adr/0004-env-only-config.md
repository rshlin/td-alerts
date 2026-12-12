# 0004. Environment-only configuration

Status: accepted

Settings come from environment variables, parsed with `caarlos0/env` into one typed `Config`.

- Each module owns its part, declared in its `app/cli/wire_<module>.go`, with its own prefix
  (`HTTP_`, `RULES_`, `TWELVEDATA_`, ...). Every field has a default that works locally.
- `Validate()` returns all problems at once, and parsing reports all parse errors together.
- Secrets use `secret.Secret`, which prints `***` in every format, including logs and JSON.
- The API key is read as `TWELVEDATA_API_KEY` and is injected by the secret store at run time; no
  value is ever written to a file.

Consequence: no config files, no flags for settings, and a misconfigured start fails with the full list.
