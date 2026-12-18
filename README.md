<div align="center">
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/logo-dark.png">
  <img src="docs/assets/logo.png" alt="삼천포 (anti-samcheonpo)" width="260">
</picture>

**삼천포는 AI 코딩 에이전트가 같은 일을 반복하거나, 요청 범위를 벗어나거나, 검사 없이 완료를 보고할 때 알려 주는 로컬 도구입니다.**

[CI](https://github.com/JinHo-von-Choi/anti-samcheonpo/actions/workflows/ci.yml) · [다운로드](https://github.com/JinHo-von-Choi/anti-samcheonpo/releases/latest) · [English](README.en.md)
</div>

## 무엇에 쓰나요?

지난 세션은 `samcheonpo audit`로 분석합니다. Claude Code나 Codex에 연결하면 작업 중에도 요청, 파일 변경, 실행 결과를 대조합니다.

- **반복 작업**을 찾습니다. 같은 조건에서 통과한 시험을 다시 돌리거나 실패 원인을 고치지 않고 재시도한 경우가 해당합니다.
- **완료 근거**를 확인합니다. 마지막 수정 뒤 관련 검사를 했는지, 실패를 숨기거나 시험을 약화했는지 살핍니다.
- **작업 범위**를 확인합니다. 요청 밖 수정, 금지한 행동, 보호 파일 변경, 승인 없는 되돌리기를 감지합니다.
- **보고와 실제 결과**를 대조합니다. 남은 일을 빠뜨린 보고, 불필요한 질문, 공개 문서에 섞인 개인 환경 정보를 알립니다.

규칙과 에이전트에 따라 기록, 안내, 실행 전 차단, 종료 보류 중 하나를 적용합니다. [지원 범위](docs/support-matrix.md)와 [차단 조건](docs/reference.md#귀띔에서-차단까지)을 확인하세요.

## 설치

[릴리즈](https://github.com/JinHo-von-Choi/anti-samcheonpo/releases/latest)에서 운영체제·CPU에 맞는 압축 파일과 `SHA256SUMS`를 받으세요. Linux·macOS·Windows의 amd64/arm64 파일을 제공합니다.

아래 예시는 Linux x86-64용 0.17.1 기준입니다. 기존 사용자는 원장을 열기 전에 [설정과 원장을 백업](docs/getting-started.md#기존-버전에서-업그레이드)하세요. 0.17.x에서 갱신한 원장은 0.16.0 이하에서 열 수 없습니다.

```sh
sha256sum --ignore-missing -c SHA256SUMS
tar -xzf samcheonpo_0.17.1_linux_amd64.tar.gz
mkdir -p ~/.local/bin
cp samcheonpo samcheonpo-hook ~/.local/bin/
export PATH="$HOME/.local/bin:$PATH"
samcheonpo --version
```

두 실행 파일은 **같은 폴더**에 둡니다. PATH는 사용 중인 셸 설정에도 추가하세요. [macOS·Windows·소스 설치와 업그레이드](docs/getting-started.md#설치와-업그레이드)

## 바로 사용하기

**1. 최근 7일간의 Codex 작업을 확인합니다.** 에이전트 연결이나 모델 호출 없이 분석 결과를 로컬 원장에 저장합니다.

```sh
samcheonpo audit --agent codex --since 7d
samcheonpo sessions --agent codex --since 7d
```

Claude Code는 `--agent claude`, MiniMax Code는 `--agent mcode`를 사용합니다. [분석 범위와 재분석](docs/reference.md#지난-세션-분석)

**2. 실시간 안내를 받으려면 에이전트를 연결합니다.** Claude Code를 쓰면 두 명령 모두 `codex`를 `claude`로 바꾸세요.

```sh
samcheonpo install --agent codex
samcheonpo doctor --agent codex
```

에이전트에서 **새 세션을 시작**하세요. 훅·플러그인 신뢰 확인이 나오면 설치한 삼천포 항목을 확인해 승인합니다. 첫 훅이 호출되면 감시 프로세스가 자동으로 시작됩니다.

Antigravity CLI(`agy`), MiniMax Code, GitHub Copilot 등도 연결할 수 있습니다. [에이전트별 연결 방법](docs/getting-started.md#에이전트-연결-확인)과 [지원 기능](docs/support-matrix.md)을 참고하세요. Python SDK 연동은 [Deep Agents 연결 안내](plugins/deepagents/README.md)에 있습니다.

**3. 평소처럼 작업하고, 경고가 나오면 판단합니다.** 아래 명령은 작업 중인 프로젝트의 사용자 터미널에서 실행합니다.

| 상황 | 명령 |
| --- | --- |
| 현재 상태를 보고 싶음 | `samcheonpo cmd summary` |
| 판정이 틀렸음 | `samcheonpo cmd keep normal` |
| 이번 한 번은 진행해야 함 | `samcheonpo cmd keep now` |
| 안내한 다음 행동을 에이전트에게 전달 | `samcheonpo cmd steer` |

Claude Code에서는 `/samcheonpo:summary`, `/samcheonpo:keep normal` 같은 슬래시 명령도 사용할 수 있습니다. Codex는 위 터미널 명령을 사용합니다.

Linux에서 에이전트를 별도 계정으로 운영할 때는 승인 명령을 관리자 계정에 둘 수 있습니다. [승인 채널 분리](docs/enterprise-deployment.md)

## 언제 작업을 막나요?

기본 설정에서는 먼저 안내합니다. 같은 목표와 대상에 대해 일부 행동을 반복하면 세션당 최대 3회까지 실행을 막습니다.

코드를 바꾼 뒤 관련 검사가 확인되지 않으면 같은 변경에 대해 최대 2회까지 종료를 보류합니다. 이후에는 미검증 상태로 종료를 허용하고 사용자에게 알립니다. [검사를 마쳤는데 다시 요구할 때](docs/agent-failure-controls.md#변경한-내용-검사하기)

수락한 보호 경로와 예산은 별도로 적용합니다. 실행 전 차단을 지원하는 에이전트가 장치 변환이나 데이터 삭제를 시도하면 첫 실행부터 승인을 요구할 수 있습니다. 사용자 터미널에서 `samcheonpo cmd effects`로 [승인 대상과 영향](docs/reference.md#중대-변경-승인)을 확인하세요.

일반 경고를 기록만 하려면 `~/.samcheonpo/config.yml`의 기존 설정에 다음을 합친 뒤 새 세션을 시작하세요.

```yaml
rollout:
  mode: shadow
```

`shadow`는 일반 안내와 자동 종료 검사를 생략합니다. 수락한 보호 경로·예산과 오류 은폐·테스트 약화 등 핵심 사전 차단은 계속 적용됩니다. [상세 동작](docs/reference.md#귀띔에서-차단까지)

연결을 해제하려면 다음을 실행하고 에이전트를 새로 시작하세요.

```sh
samcheonpo uninstall --agent codex
```

## 작업 기록 보기

`SESSION_ID`를 에이전트의 전체 세션 ID로 바꾸세요. `sessions` 목록에는 앞 8자만 표시됩니다.

```sh
samcheonpo receipt SESSION_ID
samcheonpo evidence --session SESSION_ID
samcheonpo interventions --session SESSION_ID --json
```

`receipt`는 사용량과 추정 비용을, `evidence`는 요구사항과 검사 결과를, `interventions`는 경고·차단 내역을 보여 줍니다. 비용은 토큰 사용량에 API 단가를 적용한 추정치입니다.

기록은 기본적으로 로컬에 저장합니다. 외부 판정 모델과 알림 전송은 설정에서 선택할 수 있습니다.

## 필요한 문서만 읽기

- [설치와 문제 해결](docs/getting-started.md)
- [완료 조건, 차단, 예산과 복구](docs/reference.md)
- [요구사항과 검사 결과 확인](docs/agent-failure-controls.md)
- [에이전트와 운영체제별 지원 범위](docs/support-matrix.md)
- [빌드와 평가](docs/development.md) · [분석 성능 비교](docs/development.md#분석-성능-비교)
- [변경 이력](CHANGELOG.md)

Copyright (c) 2026 Jinho Von Choi (최진호). [GNU Affero General Public License v3.0](LICENSE)으로 배포합니다.
