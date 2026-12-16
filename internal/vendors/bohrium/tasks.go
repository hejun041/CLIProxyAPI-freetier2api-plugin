package bohrium

// 本文件实现每日任务全流程（移植自 magpie 玻尔插件 checkin）：
//   1. 社区每日任务：领取可领项 → 未完成项上报 query-events 点亮 → 复查
//   2. 学术写作升级赠送（20000 光子，一次性）
//   3. 桌面客户端注册赠送（10000 光子，一次性，符合条件才领）
//   4. 新手任务核验上报
//   5. 被邀请人邀请进度补满
//
// 全部需要 brmToken；纯 API Key 账号不执行（SupportsCheckinFor 关掉入口）。

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"freetier2api-plugin/internal/core"
)

// TaskKindDaily 是玻尔每日任务族标识。
const TaskKindDaily = "bohrium_daily"

// AutoTaskCodeDaily 是一键任务里「每日任务」那一行的任务码。
const AutoTaskCodeDaily = "(每日任务)"

// RunDaily 执行一遍每日任务，返回签到结果。
func (e Endpoints) RunDaily(ctx context.Context, token string) (*core.CheckinResult, error) {
	tasks, errList := e.ClubTaskList(ctx, token)
	if errList != nil {
		return nil, errList
	}
	claimable := 0
	for _, task := range tasks {
		if task.Status == -1 {
			claimable++
		}
	}
	if claimable > 0 {
		if errClaim := e.ClubClaimAll(ctx, token); errClaim != nil {
			return nil, errClaim
		}
		if refreshed, errRefresh := e.ClubTaskList(ctx, token); errRefresh == nil {
			tasks = refreshed
		}
	}
	incomplete := filterIncomplete(tasks)
	var notes []string
	if len(incomplete) > 0 {
		overview, errOverview := e.FetchOverview(ctx, token)
		if errOverview == nil && overview.UserID != "" && overview.OrgID != "" {
			for _, task := range incomplete {
				eventOK := e.SendQueryEvent(ctx, token, overview.UserID, overview.OrgID, task.TaskKey)
				if task.TaskKey == "bohrium_science_space_client" {
					turnOK := e.RunClientTaskTurn(ctx, token)
					if !eventOK && !turnOK {
						notes = append(notes, "客户端")
					}
				} else if !eventOK {
					notes = append(notes, taskLabel(task.TaskKey))
				}
			}
			if core.SleepContext(ctx, 5*time.Second) {
				if refreshed, errRefresh := e.ClubTaskList(ctx, token); errRefresh == nil {
					tasks = refreshed
				}
				if len(filterIncomplete(tasks)) > 0 && core.SleepContext(ctx, 3*time.Second) {
					if refreshed, errRefresh := e.ClubTaskList(ctx, token); errRefresh == nil {
						tasks = refreshed
					}
				}
			}
		} else {
			notes = append(notes, "缺少 user_id/org_id")
		}
	}
	doneCount := 0
	var earned float64
	var left []string
	for _, task := range tasks {
		if task.Status == 1 {
			doneCount++
			earned += task.RewardAmount
		} else {
			left = append(left, taskLabel(task.TaskKey))
		}
	}

	var bonus strings.Builder
	if outcome, message := e.ClaimAcademicWritingReward(ctx, token); outcome == "failed" {
		bonus.WriteString(" · " + message)
	} else if outcome == "received" {
		bonus.WriteString(" · 已领取学术写作升级赠送 20000 光子")
	}
	if outcome, message := e.ClaimClientRegisterReward(ctx, token); outcome == "failed" {
		bonus.WriteString(" · " + message)
	} else if outcome == "received" {
		bonus.WriteString(" · 已领取客户端注册赠送 10000 光子")
	}
	if message := e.CheckNoviceTasks(ctx, token); message != "" {
		bonus.WriteString(" · " + message)
	}
	if message := e.CompleteInviteAskProgress(ctx, token); message != "" {
		bonus.WriteString(" · " + message)
	}

	failNote := bonus.String()
	if len(notes) > 0 {
		failNote = " · 提交失败：" + strings.Join(uniqueSorted(notes), "、") + failNote
	}
	earnedInt := int64(earned)
	if len(tasks) > 0 && doneCount == len(tasks) {
		message := fmt.Sprintf("今日任务全部完成 %d/%d · 已到账 %d 光子", doneCount, len(tasks), earnedInt)
		if claimable > 0 {
			message += fmt.Sprintf("（本次领取 %d 项）", claimable)
		}
		return &core.CheckinResult{Credit: earnedInt, Message: message + failNote}, nil
	}
	message := fmt.Sprintf("今日任务 %d/%d 已完成 · 已到账 %d 光子", doneCount, len(tasks), earnedInt)
	if len(left) > 0 {
		message += " · 未完成：" + strings.Join(left, "、")
	}
	already := claimable == 0 && len(incomplete) == 0
	return &core.CheckinResult{Already: already, Credit: earnedInt, Message: message + failNote}, nil
}

func filterIncomplete(tasks []ClubTask) []ClubTask {
	var out []ClubTask
	for _, task := range tasks {
		if task.Status != 1 {
			out = append(out, task)
		}
	}
	return out
}

func taskLabel(taskKey string) string {
	if label, okLabel := TaskLabel[taskKey]; okLabel {
		return label
	}
	return taskKey
}

func uniqueSorted(values []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, value := range values {
		if !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	sort.Strings(out)
	return out
}
