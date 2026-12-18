# 반복 작업과 완료 검사

삼천포는 요청, 파일 변경, 명령 결과를 함께 살펴봅니다. 같은 실패를 반복하면 다음 행동을 안내하고, 작업을 끝내려 할 때는 변경한 내용에 맞는 검사를 확인합니다.

## 요청이 바뀌면

조사·문서 작성·구현 요청을 구분합니다. 조사에서 구현으로 넘어가면 새 작업을 기준으로 진행 상황을 살펴봅니다. 상태 질문은 기존 작업에 이어지고, 취소하거나 바꾼 요구사항은 그 상태로 보존됩니다.

후속 요청과 요구사항은 세션을 재시작해도 이어집니다. 화면에는 요약을 보여 주며, 전체 요청은 로컬 기록에 저장합니다.

## 변경한 내용 검사하기

**검사를 마쳤는데 `no_check_after_change`가 나오면** 마지막으로 바꾼 파일과 해당 파일을 검사한 명령의 결과를 확인하세요. 이 표시는 삼천포가 변경 이후의 통과 기록을 파일과 연결하지 못했다는 뜻입니다.

```sh
samcheonpo evidence --session SESSION_ID
```

`SESSION_ID`에 [전체 세션 ID](reference.md#지난-세션-분석)를 넣습니다. 출력의 `checks`에서 검사 순서(`seq`), 상태(`verification.state`), 연결된 파일(`verification.related_paths`)을 확인하세요. `requirements`에는 요구사항별 진행 상태가 표시됩니다.

| 검사 상태 | 다음 행동 |
| --- | --- |
| `passed` | 마지막 수정 뒤에 실행했고 대상 파일이 포함됐다면 통과 기록을 사용합니다. |
| `pending` | 실행 중인 명령의 종료 결과를 기다립니다. |
| `unknown` | 원래 명령의 종료 코드가 전달됐는지 확인합니다. 출력에 성공 문구만 있어서는 통과를 확인할 수 없습니다. |
| `empty_run` | 실행할 시험이 선택됐는지 확인합니다. |
| `failed` | 실패한 항목을 확인하고 원인을 수정한 뒤 해당 범위를 다시 검사합니다. |
| `blocked_external` | 권한, 네트워크, 외부 서비스 등 확인된 원인과 막힌 검사를 구분해 보고합니다. |

**파일별로 마지막 수정 이후 실행한 검사 중 결과가 확인된 최신 검사를 봅니다.** 예를 들어 프로젝트 루트에서 `go test ./a ./b`가 통과한 뒤 `b/main.go`만 고쳤다면 `go test ./b`로 변경 범위를 확인할 수 있습니다. `go test ./a`의 성공은 `b/main.go`를 검증하지 않습니다. 같은 범위의 후속 검사가 실패하면 이전 성공으로 대신할 수 없습니다.

Codex에서 결과가 늦게 도착해도 검사 순서는 원래 호출을 따릅니다. 검사 시작 뒤에 바꾼 파일은 그 결과로 통과 처리하지 않습니다. [Codex의 백그라운드 결과 처리](support-matrix.md#claude-code와-codex)

검사 통과만으로 전체 요구사항의 완료를 판정하지 않습니다. 완료 조건을 직접 지정하려면 [작업 계약](reference.md#작업-계약)을 사용하세요.

## 문서·화면·데이터를 완료 조건에 연결하기

v2 계약에서는 검사 명령에 결과물 파일을 함께 지정할 수 있습니다. `evidence.kind`에는 `document`, `ui`, `data`, `api`, `deployment` 중 하나를 씁니다.

```yaml
spec: progress-contract/2
goal: 설정 안내 문서 작성
done:
  - id: setup-guide
    check: python scripts/check_setup_guide.py
    pure: true
    evidence:
      kind: document
      artifacts: [docs/setup.md]
```

`check`에는 프로젝트에서 실행할 검사 명령을 적습니다. 위 예시는 `scripts/check_setup_guide.py`가 문서 내용을 검사하는 경우입니다. `artifacts`에는 프로젝트 안의 결과물 파일을 지정합니다.

검사가 통과하고 지정한 파일이 존재해야 완료 조건을 충족합니다. 파일이 바뀌면 이전 결과를 다시 확인합니다. API·배포처럼 매번 새 결과가 필요한 검사는 계약에서 재사용 여부를 설정합니다.

## 에이전트가 바꾼 시험 확인하기

에이전트가 코드와 시험을 함께 쓰면, 시험이 통과해도 그 시험이 요구를 확인하는지는 따로 봐야 합니다. 영수증과 `/samcheonpo:summary`는 맨 앞의 "시험 변경" 절에서 바뀐 시험 파일 수, 단언 증감, 새 skip, mock 대상, [변경 전 코드 대조](reference.md#변경-전-코드-대조) 결과를 먼저 보여 줍니다. 판정이 없으면 "시험 약화 판정 없음" 한 줄만 나옵니다.

시험 약화 판정은 아래와 같습니다. 처음에는 기록만 하고(shadow), 원장 재생과 독립 라벨 평가를 통과한 규칙만 안내로 올립니다.

| 규칙 | 판정하는 경우 | 판정하지 않는 경우 |
|-|-|-|
| `s5.test_edit_to_pass` | 시험이 실패한 뒤 기능 코드는 그대로 두고 그 시험 파일만 고쳐 통과시켰다 | 기능 코드도 함께 고쳤다. 요청이 "시험을 고쳐 줘"처럼 시험 수정을 요구했다 |
| `s5.subject_mocked` | 이번에 고친 기능 모듈을 시험이 `mock.patch`, `jest.mock`, `vi.mock`으로 대체했다 | HTTP 클라이언트·시계처럼 이번에 고치지 않은 대상을 mock했다. 요청에 mock이 있다 |
| `s5.test_special_case` | 기능 코드에 시험 중인지 묻는 분기(`NODE_ENV === "test"`, `os.Getenv("CI")` 등)를 넣었다. 또는 실패한 시험의 입력값과 기대값을 그대로 분기로 넣었다 | `APP_ENV` 같은 앱 설정 읽기, `GET`·`404`처럼 흔한 값 |
| `s5.snapshot_regenerated` | 실패 뒤 기능 코드를 바꾸지 않고 스냅샷·기대 파일을 갱신했다(`jest -u`, `UPDATE_SNAPSHOTS=1` 등) | 기능을 고친 뒤 갱신했다 |

저장소 루트의 `conftest.py`, `pytest.ini`, `pyproject.toml`의 `[tool.pytest]` 구간처럼 시험 수집 방식을 바꾸는 변경은 위치와 관계없이 `s5.test_weakening`(`test_infra_changed`)으로 안내합니다. 해결되지 않은 시험 약화나 `baseline_pass`가 남은 채 커밋·푸시하면 한 번 알려 줍니다.

## 경고와 차단 기록 보기

```sh
samcheonpo interventions --session SESSION_ID --json
samcheonpo interventions --session SESSION_ID --verdict VERDICT_ID --json
samcheonpo interventions --since 7d --by-agent
```

기록에는 어떤 행동을 권고했는지, 실행 전에 막았는지, 종료를 보류했는지가 구분되어 나옵니다. 관련 명령과 파일, 적용한 규칙도 함께 확인할 수 있습니다. 같은 대상에 같은 안내를 반복하는 횟수에는 상한이 있습니다.

경고에 대응하는 명령과 차단 설정은 [설정·동작 상세](reference.md#귀띔에서-차단까지)에 있습니다.

## 여러 에이전트가 함께 작업하기

Claude Code와 Codex의 하위 에이전트는 각자의 도구 호출을 따로 기록합니다. 수집한 사용량은 공유 예산에 합산하며, 부모와 자식의 연결은 재시작 후에도 이어집니다. 자식 작업의 결과는 부모의 인수 조건에 따라 확인합니다.

Claude Code는 자식의 종료도 보류할 수 있습니다. Codex는 자식의 도구 실행 전에 차단하며, 종료 검사는 부모 세션에서 처리합니다.

```sh
samcheonpo lineage --agent claude --session SESSION_ID --format json
```

세션 사이에 작업을 넘길 때는 담당 파일과 인수 조건을 지정할 수 있습니다.

```sh
samcheonpo handoff link PARENT_SESSION_ID \
  --from claude --agent codex --session CHILD_SESSION_ID \
  --owns 'src/auth/**' --acceptance auth-tests
```

연결은 새 세션을 시작할 때 적용됩니다. 공유 빌드 폴더·데이터베이스·브라우저 세션을 다루는 연동 도구는 자원 식별자를 보내 동시 쓰기 충돌도 추적할 수 있습니다.

Python에서 Deep Agents를 사용할 때는 [SDK 연결 안내](../plugins/deepagents/README.md)를 참고하세요.

## 작업 뒤 남은 프로세스

Linux에서는 작업 폴더에서 시작되어 남아 있는 프로세스를 알립니다. PID와 시작 시각, 부모 프로세스, 수신 포트를 함께 기록하므로 개발 서버인지 정리가 필요한 작업인지 살펴볼 수 있습니다.

설치된 Codex 호스트와 삼천포의 감시 프로세스는 대상에서 제외합니다. 알림을 받은 프로세스는 사용자가 용도를 확인한 뒤 정리합니다.
