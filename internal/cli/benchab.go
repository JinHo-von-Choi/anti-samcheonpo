package cli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/lang"
	"math"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/bench"
)

func benchABCmd() *cobra.Command {
	var tasksDir, cfgPath, out, only string
	c := &cobra.Command{
		Use:   "ab",
		Short: lang.T("실제 에이전트로 실행 방식별 비교 실행 (하네스 유무 등)"),
		RunE: func(cmd *cobra.Command, args []string) error {
			tasks, err := bench.LoadLiveTasks(tasksDir)
			if err != nil {
				return err
			}
			if len(tasks) == 0 {
				return fmt.Errorf(lang.T("%s에 과제가 없다"), tasksDir)
			}
			cfg, err := bench.LoadABConfig(cfgPath)
			if err != nil {
				return err
			}
			schedule, err := bench.Schedule(tasks, cfg, only)
			if err != nil {
				return err
			}
			prices, err := loadPrices()
			if err != nil {
				return err
			}
			work, err := os.MkdirTemp("", "samcheonpo-ab-")
			if err != nil {
				return err
			}
			if err := cfg.PrepareHookAudit(cmd.Context(), work); err != nil {
				return err
			}
			f, err := os.OpenFile(out, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
			if err != nil {
				return err
			}
			defer f.Close()
			w := cmd.OutOrStdout()
			for order, scheduled := range schedule {
				t, a, trial := scheduled.Task, scheduled.Arm, scheduled.Trial
				r := bench.RunTrial(t, a, cfg.Arms[a], trial, cfg, prices, claudeDir(), work)
				r.RunID = filepath.Base(work)
				r.Order = order
				b, _ := json.Marshal(r)
				if _, err := f.Write(append(b, '\n')); err != nil {
					return err
				}
				st := lang.T("실패")
				if r.Verified {
					st = lang.T("완료")
				}
				amount := lang.T("미확인")
				if r.CostKnown {
					amount = commaInt(r.TotalKRW) + lang.T("원(API 등가)")
				}
				fmt.Fprintf(w, lang.T("%-10s %-24s #%d %s %s %6.0f초 %s\n"), a, t.Name, trial, st, amount, float64(r.DurationMS)/1000, r.Error)
			}
			fmt.Fprintf(w, lang.T("작업 폴더: %s\n결과: %s\n"), work, out)
			return nil
		},
	}
	c.Flags().StringVar(&tasksDir, "tasks", "bench/live", lang.T("과제 폴더"))
	c.Flags().StringVar(&cfgPath, "config", "bench/ab.yml", lang.T("실행 방식 설정"))
	c.Flags().StringVar(&out, "out", "ab-results.jsonl", lang.T("결과 파일 (이어 쓴다)"))
	c.Flags().StringVar(&only, "arm", "", lang.T("이 실행 방식만 돌린다"))
	return c
}

func benchReportCmd() *cobra.Command {
	var baseline, format string
	var margin, goal, tokenGoal float64
	var check bool
	c := &cobra.Command{
		Use:          lang.T("report <결과.jsonl>..."),
		SilenceUsage: true,
		Short:        lang.T("비교 실행 결과를 표로 만든다 (다른 도구가 제출한 결과 포함)"),
		Args:         cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var rows []bench.TrialResult
			for _, p := range args {
				fh, err := os.Open(p)
				if err != nil {
					return err
				}
				sc := bufio.NewScanner(fh)
				n := 0
				for sc.Scan() {
					n++
					if len(sc.Bytes()) == 0 {
						continue
					}
					var r bench.TrialResult
					if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
						fh.Close()
						return fmt.Errorf("%s:%d: %w", p, n, err)
					}
					if r.Arm == "" {
						fh.Close()
						return fmt.Errorf(lang.T("%s:%d: arm이 없다"), p, n)
					}
					rows = append(rows, r)
				}
				scanErr := sc.Err()
				fh.Close()
				if scanErr != nil {
					return fmt.Errorf("%s: %w", p, scanErr)
				}
			}
			if err := bench.ValidateRows(rows); err != nil {
				return err
			}
			if math.IsNaN(margin) || math.IsNaN(goal) || math.IsNaN(tokenGoal) || margin < 0 || margin > 1 || goal < 0 || goal > 1 ||
				cmd.Flags().Changed("token-goal") && (tokenGoal < 0 || tokenGoal > 1) {
				return fmt.Errorf("%s", lang.T("판정 기준은 0~1 범위여야 한다"))
			}
			ss := bench.SummarizeWithGates(rows, baseline, margin, goal)
			checkTokens := cmd.Flags().Changed("token-goal")
			if checkTokens {
				for i := range ss {
					s := &ss[i]
					s.TokenGoalThreshold = &tokenGoal
					if s.Comparison != nil && s.Comparison.TokenReduction != nil {
						passed := s.Comparison.TokenReduction.Lo >= tokenGoal
						s.MeetsTokenGoal = &passed
					}
				}
			}
			gateErr := func() error {
				if !check {
					return nil
				}
				comparisons := 0
				for _, s := range ss {
					if s.IsBaseline {
						continue
					}
					comparisons++
					met := s.MeetsCostGoal
					if checkTokens {
						met = s.MeetsTokenGoal
					}
					if s.NonInferior == nil || met == nil {
						return fmt.Errorf(lang.T("%s: 근거 부족으로 효과 판정 보류"), s.Arm)
					}
					if !*s.NonInferior || !*met {
						return fmt.Errorf(lang.T("%s: 사전 지정 완료율 또는 완료당 사용량 기준 미충족"), s.Arm)
					}
				}
				if comparisons == 0 {
					return fmt.Errorf("%s", lang.T("비교군이 없다"))
				}
				return nil
			}
			if format == "json" {
				b, _ := json.MarshalIndent(ss, "", "  ")
				fmt.Fprintln(cmd.OutOrStdout(), string(b))
				return gateErr()
			}
			if checkTokens {
				fmt.Fprintf(cmd.OutOrStdout(), lang.T("사전 기준: 성공률 허용 감소 %.1f%%p · 감시 포함 완료당 토큰 절감 %.1f%%\n"), margin*100, tokenGoal*100)
			} else {
				fmt.Fprintf(cmd.OutOrStdout(), lang.T("사전 기준: 성공률 허용 감소 %.1f%%p · 감시 포함 완료당 비용 절감 %.1f%%\n"), margin*100, goal*100)
			}
			fmt.Fprint(cmd.OutOrStdout(), bench.Markdown(ss))
			return gateErr()
		},
	}
	c.Flags().Float64Var(&margin, "success-margin", 0.02, lang.T("사전 지정 성공률 비열등 허용 감소(비율)"))
	c.Flags().Float64Var(&goal, "cost-goal", 0.15, lang.T("사전 지정 감시 포함 완료당 비용 최소 절감(비율)"))
	c.Flags().Float64Var(&tokenGoal, "token-goal", 0, lang.T("--check에서 원화 대신 감시 포함 완료당 토큰 최소 절감(비율)"))
	c.Flags().BoolVar(&check, "check", false, lang.T("근거 부족·효과 기준 미충족이면 실패 종료"))
	c.Flags().StringVar(&baseline, "baseline", "off", lang.T("기준 실행 방식"))
	c.Flags().StringVar(&format, "format", "md", "md | json")
	return c
}
