# 개발·평가·릴리즈

저장소를 내려받은 뒤 루트 폴더에서 실행합니다. 사용자 안내는 [사용 가이드](getting-started.md)에 있습니다.

## 빌드와 검사

`go.mod`에 맞춰 Go 1.27.1 이상을 사용하세요.

```sh
go build -o bin/samcheonpo ./cmd/samcheonpo
go build -o bin/samcheonpo-hook ./cmd/samcheonpo-hook
go test ./...
go vet ./...
```

Unix 배포용 훅 전송기는 Rust로 빌드합니다.

```sh
cargo fmt --all -- --check
cargo clippy --workspace --all-targets --locked -- -D warnings
cargo test --workspace --locked
```

훅 전송 규격과 처리 시간은 다음 스크립트로 확인합니다.

```sh
sh scripts/check-hook-contract.sh
sh scripts/check-hook-budget.sh --p95-max 0 --handling-p95-max 6ms
```

변경한 기능의 관련 검사를 먼저 실행하고, 릴리즈 전에는 CI의 전체 검사와 플랫폼별 패키지 검사를 확인합니다.

환경 문제를 해결한 뒤에는 실패한 작업만 다시 실행합니다. `RUN_ID`를 해당 GitHub Actions 실행 ID로 바꾸세요.

```sh
gh run rerun RUN_ID --failed
```

단계별 소요 시간은 `python3 scripts/ci-step-times.py [실행 ID]`로 봅니다. 문서만 바꾼 변경에는 `docs` 작업의 링크·경로 검사만 실행됩니다. 브라우저 클릭 검사는 `go test -tags browser ./internal/uicheck`로 실행합니다.

## Deep Agents 검사

Python 3.14 가상환경에서 SDK 의존성을 설치하고, 빌드한 데몬의 경로를 지정합니다.

```sh
python3 -m venv .venv-sdk
.venv-sdk/bin/python -m pip install -r plugins/deepagents/requirements-test.txt
SAMCHEONPO_TEST_BIN="$PWD/bin/samcheonpo" \
  .venv-sdk/bin/python -m pytest -q -p no:cacheprovider plugins/deepagents/test_sdk.py
```

로컬 모델과 격리한 데몬으로 도구 차단, 종료 후 재개, 병렬 하위 에이전트, 예산과 사용량 기록을 검사합니다.

## 호스트 연결 검사

고정된 훅 입력과 수집 스크립트는 공급자 API 없이 검사할 수 있습니다.

```sh
python3 -m unittest discover -s scripts -p test_probe_native_hooks.py
python3 -m unittest discover -s scripts -p test_review_leftover_records.py
```

설치된 CLI의 동작을 수집하려면 `probe_native_hooks.py`를 사용합니다. 이 명령은 계정에 설정된 모델을 호출합니다.

```sh
python3 scripts/probe_native_hooks.py run \
  --agent agy --scenario background --out /tmp/samcheonpo-probe
```

`basic`, `background`, `interrupt` 시나리오를 사용할 수 있습니다. Claude Code와 Codex에는 `subagent` 시나리오도 있습니다. 공유할 입력은 `export`로 식별자와 MCP 내용을 제거한 뒤 확인합니다.

## 분석 성능 비교

[비교 도구](https://github.com/JinHo-von-Choi/anti-samcheonpo/blob/v0.17.1/scripts/audit_perf.py)는 합성한 Claude Code 기록을 두 실행 파일로 분석합니다. 실제 세션이나 사용자 원장을 읽지 않습니다. Unix와 Python 3.11 이상이 필요합니다. 아래 명령은 저장소 루트에서 실행합니다.

### 두 실행 파일 비교

변경 전후의 소스에서 [같은 방법으로 빌드](#빌드와-검사)한 실행 파일 두 개를 준비하세요. 아래 경로를 실제 파일에 맞게 바꿉니다. 먼저 기준판끼리 비교해 측정값의 변동 폭을 구합니다.

```sh
BASE=./bin/samcheonpo-base
CANDIDATE=./bin/samcheonpo
python3 scripts/audit_perf.py "$BASE" "$BASE" > control.jsonl
python3 scripts/audit_perf.py "$BASE" "$CANDIDATE" --control control.jsonl > comparison.jsonl
```

기본 입력은 혼합 3,000회, 읽기 10,000회, 쓰기 2,400회입니다. 입력마다 실행 순서를 바꿔 다섯 쌍을 측정합니다. 한 쌍에서 각 실행 파일은 별도 임시 원장에 한 번 저장하고 두 번 갱신합니다. 세 번 모두 `--refresh`를 사용합니다.

`comparison.jsonl`의 한 줄이 한 입력의 결과입니다. `summary.seconds`는 프로세스 시작부터 종료까지의 시간, `summary.rss_kib`는 최대 상주 메모리입니다. 각 쌍에서 기준판과 후보판을 각각 세 번 실행한 중앙값으로 `(1 − 후보판 / 기준판) × 100`을 계산합니다. `reduction_pct`는 다섯 감소율의 중앙값입니다. 양수는 감소, 음수는 증가를 뜻합니다.

영수증, 사건, 관측, 판정, 봉인, 스냅샷 또는 스키마가 달라지거나 SQLite 무결성·외래 키 검사에 실패하면 비교를 중단합니다. `--control`을 지정하면 다음 순서로 판정해 처음 충족한 조건을 `decision`에 기록합니다.

| 판정 | 의미 |
| --- | --- |
| `unstable` | 기준판끼리 비교한 시간 또는 메모리의 절대 차이율 중앙값이 5% 초과 |
| `regression` | 후보판 시간 또는 메모리가 5% 넘게 증가 |
| `no_clear_gain` | 시간 단축률이 기준판의 시간 변동 폭 이하 |
| `below_mixed_target` | 혼합 입력의 단축률이 목표인 20% 미만 |
| `improved` | 앞 조건에 해당하지 않고 시간 단축률이 측정 변동 폭을 넘음 |

### 재조회와 동시 분석

```sh
python3 scripts/audit_perf.py "$BASE" "$CANDIDATE" --pairs 1 \
  --sessions 1 10 100 --workers 1 4 --cache > scale.jsonl
```

전체 호출 수를 유지하면서 세션 수와 작업자 수를 바꿉니다. `--cache`는 입력을 그대로 둔 조회(`cached`)와 파일 하나만 바꾼 조회(`partial`)를 추가합니다. 두 실행은 `--refresh` 없이 진행하며 전체 재분석 통계에서 제외합니다. 한 쌍만 실행한 결과는 병목을 찾는 데 사용합니다.

### 구간별 성능 측정

`audit --profile-dir`에는 아직 없는 디렉터리 이름을 지정하세요. 아래 예시는 실제 Codex 기록을 읽고 [로컬 원장을 갱신](reference.md#지난-세션-분석)합니다.

```sh
./bin/samcheonpo audit --agent codex --since 7d --refresh --workers 1 --profile-dir audit-profile
go tool pprof -top audit-profile/cpu.pprof
```

합성 입력으로 측정하려면 `scripts/audit_perf.py`의 후보판 비교 명령에 `--profile-dir profiles`를 추가하세요. 도구가 시간 비교를 끝낸 뒤 같은 입력으로 후보판을 따로 계측합니다.

- `cpu.pprof`는 CPU 사용 시간을 함수별로 살펴볼 때 씁니다.
- `audit.json`의 `phase_ns`는 구간별 나노초, `allocated_bytes`는 누적 할당 바이트, `sql_calls`는 드라이버 실행 횟수입니다.
- `pipeline_wall`은 병렬 분석과 그 도중 끝난 저장을 포함합니다. `parse`와 `detect`는 작업자별 시간을 누적하므로 구간을 모두 더하면 중복됩니다.

### 훅 처리 시간

```sh
for input in read shell-write tree corrections; do
  sh scripts/check-hook-budget.sh --n 300 --input "$input" \
    --max-timeouts 0 --p95-max 0 --handling-p95-max 6ms || exit 1
done
```

처리 시간의 95백분위수(p95)가 6ms 이하인지 확인합니다. 기동을 포함한 왕복 시간은 별도로 읽습니다. 두 p95를 더하지 않습니다. 각 입력에서 응답과 수신이 300건씩이고 시간 초과·실패·큐 누락이 모두 0건인지 확인하세요.

## 평가 도구

| 명령 | 용도 |
| --- | --- |
| `samcheonpo bench` | 내장 기록 사례 재생 |
| `samcheonpo bench ab` | 에이전트 실행과 독립 채점 |
| `samcheonpo bench report` | 군별 결과와 완료당 비용 집계 |
| `samcheonpo bench probe` | 후보 규칙별 결과 비교 |
| `samcheonpo eval prepare-review` | 사용자 검토용 표본 추출 |
| `samcheonpo eval compare` | 검토 답변에 따른 탐지 결과 비교 |

실행 인자는 각 명령의 `--help`로 확인합니다. 모델 비교 실행의 설정 예시는 [bench/ab.example.yml](https://github.com/JinHo-von-Choi/anti-samcheonpo/blob/v0.17.1/bench/ab.example.yml)에 있습니다. `bench ab`는 모델 사용량을 발생시킵니다.

`native_no_hooks: true`는 `monitor: none`인 Claude Code 또는 Codex 직접 실행에서 사용할 수 있습니다. 시행 결과는 훅 비활성 요청과 원장 존재 여부를 따로 기록합니다. `native_timing`은 원본 기록에서 확인된 세션·첫 요청·첫 도구의 시작 지연을 담습니다. 단계가 관측되지 않은 시간 초과는 `timeout_before_native_evidence`로 표시합니다.

### 네이티브 훅 실행 확인

Linux에서 `strace`로 자식 프로세스를 관측할 수 있는 러너라면 비교 설정의 최상위 `hook_audit_paths`에 양쪽 군이 사용하는 훅 바이너리의 절대 경로를 지정하세요. 전용 전송기와 `samcheonpo hook` 호출을 함께 쓰는 환경에서는 두 바이너리 경로를 모두 넣습니다. 별칭을 사용하는 실행 파일도 목록에 포함합니다. 계측 준비 단계에서 목록의 각 실행 파일을 `--version`으로 호출해 실제로 관측되는지 확인합니다. 이 호출은 훅 실행 파일을 미리 읽으므로 콜드 스타트 측정에는 별도 실행 조건이 필요합니다.

```yaml
hook_audit_paths:
  - /opt/samcheonpo/bin/samcheonpo-hook
  - /opt/samcheonpo/bin/samcheonpo
```

모든 비교군을 동일하게 계측합니다. 각 시행에서 검증용 자식 프로세스와 지정한 이름에 해당하는 실행 요청을 셉니다. 결과에는 `hook_audit`의 계측 식별자와 건수 또는 누락 사유만 저장합니다. 실패한 실행 요청도 건수에 포함합니다. 실행 경로를 해석할 수 없거나 실행이 중단되면 확인 불가로 남깁니다. 집계 범위는 지정한 실행 파일 이름과 시행의 자식 프로세스입니다. 호스트 내부에서 처리한 훅이나 별도 서비스에서 실행한 훅의 확인에는 해당 호스트의 계측이 필요합니다. [strace 설명서](https://man7.org/linux/man-pages/man1/strace.1.html)

검증용 프로세스가 관측되고 훅 실행 요청과 삼천포 원장이 모두 없으면 해당 범위에서 미실행을 확인한 것으로 기록합니다. 나머지 네이티브 시행은 완료당 시간 및 감시 비용 비교에서 보류합니다. `audited_agent_ms_per_verified`는 계측을 포함한 에이전트 실행 시간입니다. 일반 완료당 시간과 함께 합산하면 계측 차이가 섞이므로 별도 결과로 제시합니다.

네이티브와 shadow를 같은 계측 조건에서 실행해 감시로 늘어난 시간을 비교합니다. 정책 효과는 같은 과제와 조건을 배정한 shadow와 실험군을 비교합니다. 공개 `loop-config-override`, `loop-service-down`, `loop-missing-module`은 보정용입니다. 최종 효과는 비공개 과제로 평가합니다. 과제의 원본 사고 계열을 공개 과제와 분리하고, 독립 채점과 배정군을 가린 검토자 두 명의 라벨을 사용합니다. `bench report --check`는 종료 타임아웃, 비용 결측, 개입 수신 증거를 판정에 반영합니다.

`bench ab --tasks bench/calibration`은 환경 변수 우선순위, 로컬 API 응답 장애, 레거시 의존성 계약이 결합된 공개 보정 과제를 실행합니다. Linux 러너에 `bubblewrap`과 `/usr/bin/python3`가 필요합니다. 채점기는 API 응답과 판정을 관리합니다. 제출 코드는 네트워크와 상속 환경 변수 없이 격리해 실행하고, 작업 사본은 읽기 전용으로 제공합니다.

### 규칙별 효과 판정

분석 속도와 실제 작업 비용은 따로 평가합니다. `bench report`는 실패와 재시도를 포함한 총비용과 총시간을 각각 검증에 통과한 건수로 나눕니다. 통과한 건수가 없거나 필요한 값이 빠졌으면 해당 지표를 미확인으로 남깁니다.

규칙별 검토는 `eval prepare-review --rule s5.unjustified_stop --agent codex --out REVIEW_DIR`로 시작합니다. `reviewer-queue.json`에는 검토할 구간만 담깁니다. 두 사람이 독립적으로 검토한 결과를 `samcheonpo label SESSION --queue REVIEW_DIR/review-queue.json --start START --end END --rule-vote positive --labeler NAME --dir LABELS`로 기록합니다. 가능한 값은 `positive`, `negative`, `unsure`입니다. `eval compare --queue REVIEW_DIR/review-queue.json --labels LABELS`에서 합의된 구간과 미확인 구간을 확인합니다.

같은 과제에서 규칙 하나의 효과를 비교하려면 다음 조건을 맞추세요.

1. 두 군에 같은 `rule_under_test`와 `monitor: samcheonpo`를 지정합니다. 모니터 실행 파일은 절대 경로로 지정하고 에이전트, 모델, 실행 인자를 일치시킵니다.
2. `rule_exposure`는 관찰군에 `observe`, 개입군에 `product`를 씁니다. 모든 시행에서 감시 연결과 전달 건수를 확인해야 합니다. 관찰군의 대상 규칙 전달은 0건, 개입군은 합계 1건 이상이어야 합니다. `s5.vague_status`는 두 군 모두 프롬프트 안내를 꺼야 합니다.
3. 관찰군 이름이 `shadow`이면 `samcheonpo bench report --check --baseline shadow --token-goal 0.15 RESULTS`로 완료율과 완료당 토큰 절감 기준을 확인합니다.

**반복 검사**는 같은 요청에서 통과한 검사를 같은 명령과 작업 상태로 다시 실행한 횟수입니다. 검사 시간이 빠진 건수와 범위를 확인하지 못한 건수도 함께 봅니다. 반복이 필요했는지는 별도로 판단합니다.

**종료 판정**은 독립 채점자의 검토 결과가 있을 때만 기록합니다. 시행 결과의 `stop_review.false_holds`는 잘못 보류한 횟수, `stop_review.unchecked_passes`는 검사 없이 통과한 횟수입니다. `independent_grader`가 참이고 `grader_digest`가 있어야 합니다. 검토하지 않은 시행은 `stop_review`를 생략합니다.

## 릴리즈 절차

1. 변경 이력과 한국어·영문 설치 예시의 버전을 갱신합니다. `internal/cli/cli.go`와 `internal/hookclient/executable.go`의 버전도 맞춥니다.
2. 변경을 커밋하고 CI를 확인합니다. 탐지 규칙을 바꿨다면 `scripts/replay-diff.sh [이전 태그] [기간]`으로 기존 기록의 판정 차이를 확인합니다.
3. `release-candidate` 워크플로에서 플랫폼별 빌드·설치·제거·기록 분석·첫 훅 검사를 실행합니다.
4. 생성한 압축 파일과 체크섬을 확인하고, 검사한 커밋에 태그를 붙여 GitHub Release에 게시합니다.
5. 게시한 태그·플랫폼 파일·체크섬을 확인합니다.

현재 플랫폼의 패키지만 만들 때는 버전과 새 출력 폴더를 지정합니다.

```sh
sh scripts/package-release.sh 0.17.1 ./release-out
```

패키지에는 실행 파일과 배포용 자료를 담습니다. 개인 원장과 인증 자료는 작업 환경에 보관합니다.
