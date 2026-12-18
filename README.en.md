<div align="center">
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/logo-dark.png">
  <img src="docs/assets/logo.png" alt="Samcheonpo (anti-samcheonpo)" width="260">
</picture>

**Samcheonpo is a local tool that flags repeated work, out-of-scope edits, and completion claims without supporting checks.**

[CI](https://github.com/JinHo-von-Choi/anti-samcheonpo/actions/workflows/ci.yml) · [Download](https://github.com/JinHo-von-Choi/anti-samcheonpo/releases/latest) · [한국어](README.md)
</div>

## What is it for?

Run `samcheonpo audit` to review past sessions. Connect Claude Code or Codex to compare requests, file changes, and command results as the agent works.

- **Repeated work** includes rerunning a passing test with unchanged inputs or retrying a failure without a fix.
- **Completion checks** flag untested changes, hidden failures, and weakened tests.
- **Scope checks** cover unrequested edits, forbidden actions, changes to protected files, and unauthorized rollbacks.
- **Reporting checks** flag omitted work, unnecessary questions, and local machine details in public documents.

Depending on the [agent](docs/support-matrix.md) and [rule](docs/reference.md#귀띔에서-차단까지), Samcheonpo records the finding, advises the agent, blocks a tool call, or holds the end of a turn.

## Install

Download the archive for your OS and CPU, plus `SHA256SUMS`, from [Releases](https://github.com/JinHo-von-Choi/anti-samcheonpo/releases/latest). Archives are provided for Linux, macOS, and Windows on amd64 and arm64.

The example uses 0.17.1 for Linux x86-64. Before upgrading, stop the daemon and [back up your data](docs/getting-started.md#기존-버전에서-업그레이드). Versions 0.16.0 and earlier cannot open a ledger upgraded to schema 18.

```sh
sha256sum --ignore-missing -c SHA256SUMS
tar -xzf samcheonpo_0.17.1_linux_amd64.tar.gz
mkdir -p ~/.local/bin
cp samcheonpo samcheonpo-hook ~/.local/bin/
export PATH="$HOME/.local/bin:$PATH"
samcheonpo --version
```

Keep both executables in the **same directory** and add it to your shell's persistent PATH. On macOS, download the `darwin` archive and check it with `shasum -a 256 -c SHA256SUMS --ignore-missing`. On Windows, extract both `.exe` files to one directory on PATH and install Git for Windows for shell checks.

To install from source, use Go 1.27.1 or later and install both commands.

```sh
go install github.com/JinHo-von-Choi/anti-samcheonpo/cmd/samcheonpo@v0.17.1
go install github.com/JinHo-von-Choi/anti-samcheonpo/cmd/samcheonpo-hook@v0.17.1
```

## Start using it

**1. Review the last seven days of Codex sessions.** No model call or agent connection is required. Analysis results are saved to a local ledger.

```sh
samcheonpo audit --agent codex --since 7d
samcheonpo sessions --agent codex --since 7d
```

Use `--agent claude` for Claude Code or `--agent mcode` for MiniMax Code. See [audit options](docs/reference.md#지난-세션-분석).

**2. Connect your agent for live feedback.** For Claude Code, replace `codex` with `claude` in both commands.

```sh
samcheonpo install --agent codex
samcheonpo doctor --agent codex
```

Start a **new agent session**. If the agent asks you to trust hooks or a plugin, review and approve the installed Samcheonpo entry. The first hook starts the monitor automatically.

Antigravity CLI (`agy`), MiniMax Code, GitHub Copilot and other agents are also supported. See [connection instructions](docs/getting-started.md#에이전트-연결-확인) and the [support matrix](docs/support-matrix.md). For Python applications, see the [Deep Agents integration](plugins/deepagents/README.md).

**3. Review warnings.** Run these commands in your own terminal from the project directory.

| Need | Command |
| --- | --- |
| Review current status | `samcheonpo cmd summary` |
| Reject an incorrect finding | `samcheonpo cmd keep normal` |
| Allow this occurrence | `samcheonpo cmd keep now` |
| Send the suggested next step to the agent | `samcheonpo cmd steer` |

Claude Code also supports slash commands such as `/samcheonpo:summary` and `/samcheonpo:keep normal`. Codex uses the terminal commands above.

On Linux, run the agent under a separate account to keep approval commands under the administrator account. [Separate approval channel](docs/enterprise-deployment.md)

## When does it block work?

By default, Samcheonpo gives advice first. Selected rules can block a repeated action on the same goal and target up to three times per session.

If a code change lacks a relevant check, Samcheonpo can hold the end of a turn twice for that change. It then allows the turn to end and reports the change as unverified. See [how checks are matched to edits](docs/agent-failure-controls.md#변경한-내용-검사하기).

Accepted path protections and budgets apply separately. Hosts that support pre-tool blocking can require approval before the first attempt to reshape an array or erase data. Run `samcheonpo cmd effects` in your terminal to review the target and consequences. Approvals last ten minutes and cover one matching call. Unresolved reservations survive restarts. [Approval and recovery](docs/reference.md#중대-변경-승인)

To record ordinary findings without advice, merge this into `~/.samcheonpo/config.yml` and start a new session.

```yaml
rollout:
  mode: shadow
```

Accepted protected paths, budgets and core pre-tool guards such as error hiding and test weakening still apply in shadow mode. See [blocking rules](docs/reference.md#귀띔에서-차단까지).

To disconnect, uninstall the integration and start a new agent session:

```sh
samcheonpo uninstall --agent codex
```

Records and user-modified configuration are preserved. See the [upgrade guide](docs/getting-started.md#기존-버전에서-업그레이드) when replacing an existing installation.

## Review session records

Replace `SESSION_ID` with the full ID from your agent. The `sessions` list displays only the first eight characters.

```sh
samcheonpo receipt SESSION_ID
samcheonpo evidence --session SESSION_ID
samcheonpo interventions --session SESSION_ID --json
```

`receipt` shows usage and estimated costs at API prices. `evidence` shows requirements and check results. `interventions` shows advice and blocks.

Records stay local by default. External judging and notifications are optional settings.

In-session messages follow the language you write in (Korean or English; other languages get English). Amounts are shown in dollars in English sessions.

## Documentation

The detailed guides are in Korean.

- [Setup, upgrades, and troubleshooting](docs/getting-started.md)
- [Completion checks, limits, and rollback](docs/reference.md)
- [Requirements and verification results](docs/agent-failure-controls.md)
- [Agent and platform support](docs/support-matrix.md)
- [Builds and evaluation](docs/development.md) · [Audit benchmarks](docs/development.md#분석-성능-비교)
- [Changelog](CHANGELOG.md)

Copyright (c) 2026 Jinho Von Choi (최진호). Licensed under the [GNU Affero General Public License v3.0](LICENSE).
