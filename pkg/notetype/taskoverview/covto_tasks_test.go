package taskoverview

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/i5heu/MentisEterna/pkg/notetype/plugintest"
	"pgregory.net/rapid"
)

// TestCovtoSumTimeUsed_Table covers every formatting branch of sumTimeUsed.
func TestCovtoSumTimeUsed_Table(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		timeUsed []string
		want     string
	}{
		// No tasks must yield "0h"; failure would render an empty dashboard total as blank.
		"no tasks": {timeUsed: nil, want: "0h"},
		// Tasks without time_used must be skipped; failure would count empty strings as errors or garbage.
		"empty entries skipped": {timeUsed: []string{"", ""}, want: "0h"},
		// Minute-only totals must render as "Nm"; failure would show "0h 30m" style noise.
		"minutes only": {timeUsed: []string{"30m"}, want: "30m"},
		// Exact hours must render as "Nh" without a trailing "0m".
		"hours only": {timeUsed: []string{"2h"}, want: "2h"},
		// Combined hours and minutes must render as "Nh Nm".
		"hours and minutes": {timeUsed: []string{"1h30m"}, want: "1h 30m"},
		// Values must accumulate across tasks; failure would report only the last task's time.
		"sums across tasks": {timeUsed: []string{"2h", "45m"}, want: "2h 45m"},
		// Days convert at 8h per day; failure would undercount day-sized estimates.
		"days convert to hours": {timeUsed: []string{"1d"}, want: "8h"},
		// Day plus hour components must add up.
		"days plus hours": {timeUsed: []string{"1d", "2h"}, want: "10h"},
		// Unparseable strings contribute zero rather than failing the whole stat.
		"garbage counts as zero": {timeUsed: []string{"abc", "1h"}, want: "1h"},
		// Minute overflow must carry into hours.
		"minutes carry into hours": {timeUsed: []string{"90m"}, want: "1h 30m"},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tasks := make([]TaskSummary, 0, len(tc.timeUsed))
			for _, tu := range tc.timeUsed {
				tasks = append(tasks, TaskSummary{TimeUsed: tu})
			}
			if got := sumTimeUsed(tasks); got != tc.want {
				t.Fatalf("sumTimeUsed(%v) = %q, want %q", tc.timeUsed, got, tc.want)
			}
		})
	}
}

// TestCovtoSumTimeUsed_Rapid proves the format/parse round-trip invariant:
// parsing the human-readable total must return the exact summed minutes.
func TestCovtoSumTimeUsed_Rapid(t *testing.T) {
	t.Parallel()

	// Invariant: parseTimeToMinutes(sumTimeUsed(tasks)) == sum of parseTimeToMinutes(each time_used); failure would make the displayed total disagree with the score math.
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 6).Draw(rt, "n")
		tasks := make([]TaskSummary, 0, n)
		wantMinutes := 0
		for i := 0; i < n; i++ {
			minutes := rapid.IntRange(0, 3000).Draw(rt, fmt.Sprintf("minutes_%d", i))
			encoded := fmt.Sprintf("%dm", minutes)
			tasks = append(tasks, TaskSummary{TimeUsed: encoded})
			wantMinutes += minutes
		}
		total := sumTimeUsed(tasks)
		if got := parseTimeToMinutes(total); got != wantMinutes {
			rt.Fatalf("parseTimeToMinutes(sumTimeUsed) = %d, want %d (total string %q)", got, wantMinutes, total)
		}
	})
}

// TestCovtoParseTimeToMinutes_Edges covers the parser's degenerate inputs that
// the rapid round-trip test cannot generate.
func TestCovtoParseTimeToMinutes_Edges(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		in   string
		want int
	}{
		// Empty input must be zero; failure would break the empty time_estimation default.
		"empty": {in: "", want: 0},
		// Whitespace-only input must trim to zero.
		"whitespace only": {in: "   ", want: 0},
		// Surrounding spaces must be ignored.
		"surrounding spaces": {in: "  2h  ", want: 120},
		// Inner space between components must still parse both parts.
		"inner space": {in: "1h 30m", want: 90},
		// A unit with no digits must contribute zero, not panic.
		"unit without digits": {in: "h", want: 0},
		// Garbage without any known unit must be zero.
		"no known unit": {in: "abc", want: 0},
		// Non-digit characters inside a number are skipped by parseLeadingInt.
		"digits extracted from noise": {in: "a1b2m", want: 12},
		// Combined day/hour/minute components must all accumulate.
		"day hour minute combo": {in: "1d2h30m", want: 8*60 + 2*60 + 30},
		// A leading minus sign is not a digit and is skipped; failure would produce negative durations.
		"minus sign ignored": {in: "-5m", want: 5},
		// Hours alone.
		"hours alone": {in: "3h", want: 180},
		// Days alone.
		"days alone": {in: "2d", want: 2 * 8 * 60},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if got := parseTimeToMinutes(tc.in); got != tc.want {
				t.Fatalf("parseTimeToMinutes(%q) = %d, want %d", tc.in, got, tc.want)
			}
		})
	}
}

// TestCovtoTrimSpace_Table covers the hand-rolled whitespace trimmer directly.
func TestCovtoTrimSpace_Table(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		in   string
		want string
	}{
		// Empty string stays empty; failure would panic on index out of range.
		"empty": {in: "", want: ""},
		// All-space string trims to empty.
		"all spaces": {in: "   ", want: ""},
		// Leading spaces are removed.
		"leading": {in: "  x", want: "x"},
		// Trailing spaces are removed.
		"trailing": {in: "x  ", want: "x"},
		// Both sides are removed.
		"both sides": {in: "  x  ", want: "x"},
		// Already-trimmed strings pass through unchanged.
		"already clean": {in: "x", want: "x"},
		// Inner spaces are preserved (only the ends trim).
		"inner preserved": {in: " a b ", want: "a b"},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if got := trimSpace(tc.in); got != tc.want {
				t.Fatalf("trimSpace(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestCovtoComputeDueInDays_Table covers the due-date parsing branches.
func TestCovtoComputeDueInDays_Table(t *testing.T) {
	t.Parallel()

	startOfToday := time.Date(2026, 7, 12, 0, 0, 0, 0, time.UTC)
	cases := map[string]struct {
		dueDate string
		want    *int
	}{
		// Empty due date means "no due date" (nil), not day zero; failure would mark undated tasks as due today.
		"empty": {dueDate: "", want: nil},
		// Unparseable dates must degrade to nil rather than error; failure would break scoring on legacy data.
		"invalid date": {dueDate: "not-a-date", want: nil},
		// A wrong-shaped date must also degrade to nil.
		"wrong shape": {dueDate: "2026-13-45", want: nil},
		// Due today must be exactly 0 days out.
		"due today": {dueDate: "2026-07-12", want: covtoIntPtr(0)},
		// Due tomorrow must be 1 day out.
		"due tomorrow": {dueDate: "2026-07-13", want: covtoIntPtr(1)},
		// Overdue dates must be negative so urgency math can rank them highest.
		"overdue": {dueDate: "2026-07-10", want: covtoIntPtr(-2)},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := computeDueInDays(tc.dueDate, startOfToday)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Fatalf("computeDueInDays(%q) mismatch (-want +got):\n%s", tc.dueDate, diff)
			}
		})
	}
}

// covtoIntPtr is a tiny helper for table literals.
func covtoIntPtr(i int) *int { return &i }

// TestCovtoComputeStats_Table covers status counting, averages, and the
// overdue rule of computeStats.
func TestCovtoComputeStats_Table(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		tasks []TaskSummary
		want  TaskStats
	}{
		// Zero tasks must produce zeroed stats with a "0h" total; failure would divide by zero or render blank averages.
		"empty": {tasks: nil, want: TaskStats{TotalTimeUsed: "0h"}},
		// Each status bucket must be counted; failure would misreport the dashboard counters.
		"status buckets": {
			tasks: []TaskSummary{
				{Status: "todo", Priority: 2, Difficulty: 4, Fun: 1},
				{Status: "in_progress", Priority: 4, Difficulty: 6, Fun: 3},
				{Status: "done", Priority: 6, Difficulty: 8, Fun: 5},
			},
			want: TaskStats{Total: 3, Todo: 1, InProgress: 1, Done: 1, AvgPriority: 4, AvgDifficulty: 6, AvgFun: 3, TotalTimeUsed: "0h"},
		},
		// An open task with a past due date must count as overdue.
		"overdue open task": {
			tasks: []TaskSummary{
				{Status: "todo", DueDate: "2000-01-01"},
			},
			want: TaskStats{Total: 1, Todo: 1, Overdue: 1, TotalTimeUsed: "0h"},
		},
		// A done task with a past due date must NOT count as overdue; failure would punish completed work.
		"done task never overdue": {
			tasks: []TaskSummary{
				{Status: "done", DueDate: "2000-01-01"},
			},
			want: TaskStats{Total: 1, Done: 1, Overdue: 0, TotalTimeUsed: "0h"},
		},
		// A future due date must not count as overdue.
		"future due not overdue": {
			tasks: []TaskSummary{
				{Status: "todo", DueDate: "2999-01-01"},
			},
			want: TaskStats{Total: 1, Todo: 1, Overdue: 0, TotalTimeUsed: "0h"},
		},
		// Time_used values must flow into the human-readable total.
		"total time used": {
			tasks: []TaskSummary{
				{Status: "done", TimeUsed: "1h"},
				{Status: "todo", TimeUsed: "30m"},
			},
			want: TaskStats{Total: 2, Todo: 1, Done: 1, TotalTimeUsed: "1h 30m"},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := computeStats(tc.tasks)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Fatalf("computeStats mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// TestCovtoLoadAllTasks_Edges covers the empty result, subtask count
// attachment, and the database error paths of the task loaders.
func TestCovtoLoadAllTasks_Edges(t *testing.T) {
	t.Parallel()

	t.Run("NoTasksReturnsEmptySlice", func(t *testing.T) {
		// With zero task notes the loader must return a non-nil empty slice; failure would nil-panic range loops downstream.
		d, _, _ := newDailyRegressionDB(t)
		tasks, err := loadAllTasks(d.DB)
		if err != nil {
			t.Fatalf("loadAllTasks: %v", err)
		}
		if tasks == nil || len(tasks) != 0 {
			t.Fatalf("loadAllTasks = %#v, want non-nil empty slice", tasks)
		}
	})

	t.Run("SubtaskCountsAttached", func(t *testing.T) {
		// Subtask done/total counts must be attached to each task; failure would drop the dashboard progress bars.
		d, _, taskPlugin := newDailyRegressionDB(t)
		taskID := plugintest.CreateNote(t, d, "Task", taskPlugin)
		if _, err := d.Exec(`INSERT INTO ct_task_config (note_id, status, priority) VALUES (?, 'todo', 5)`, taskID); err != nil {
			t.Fatalf("seed task config: %v", err)
		}
		if _, err := d.Exec(`INSERT INTO ct_task_subtasks (note_id, label, checked) VALUES (?, 'a', 1), (?, 'b', 0), (?, 'c', 1)`, taskID, taskID, taskID); err != nil {
			t.Fatalf("seed subtasks: %v", err)
		}

		tasks, err := loadAllTasks(d.DB)
		if err != nil {
			t.Fatalf("loadAllTasks: %v", err)
		}
		if len(tasks) != 1 {
			t.Fatalf("loaded %d tasks, want 1", len(tasks))
		}
		if tasks[0].SubtasksTotal != 3 || tasks[0].SubtasksDone != 2 {
			t.Fatalf("subtask counts = %d/%d, want 2/3", tasks[0].SubtasksDone, tasks[0].SubtasksTotal)
		}
		if tasks[0].Priority != 5 || tasks[0].Status != "todo" {
			t.Fatalf("task fields = priority %d status %q, want 5/todo", tasks[0].Priority, tasks[0].Status)
		}
	})

	t.Run("TaskNoteWithoutConfigUsesDefaults", func(t *testing.T) {
		// A task note with no ct_task_config row must load with COALESCE defaults; failure would drop config-less tasks from the dashboard.
		d, _, taskPlugin := newDailyRegressionDB(t)
		taskID := plugintest.CreateNote(t, d, "Bare task", taskPlugin)

		tasks, err := loadAllTasks(d.DB)
		if err != nil {
			t.Fatalf("loadAllTasks: %v", err)
		}
		if len(tasks) != 1 || tasks[0].NoteID != taskID {
			t.Fatalf("loaded = %+v, want the bare task", tasks)
		}
		if tasks[0].Status != "todo" || tasks[0].Recurring != "none" {
			t.Fatalf("defaults = status %q recurring %q, want todo/none", tasks[0].Status, tasks[0].Recurring)
		}
	})

	t.Run("MissingTaskConfigTableErrors", func(t *testing.T) {
		// A dropped ct_task_config must surface an error; failure would silently show an empty dashboard.
		d, _, _ := newDailyRegressionDB(t)
		if _, err := d.Exec(`DROP TABLE ct_task_config`); err != nil {
			t.Fatalf("drop table: %v", err)
		}
		if _, err := loadAllTasks(d.DB); err == nil {
			t.Fatal("loadAllTasks with dropped ct_task_config = nil, want error")
		}
	})

	t.Run("MissingSubtasksTableErrors", func(t *testing.T) {
		// A dropped ct_task_subtasks must surface an error from the count attachment; failure would hide schema drift.
		d, _, _ := newDailyRegressionDB(t)
		if _, err := d.Exec(`DROP TABLE ct_task_subtasks`); err != nil {
			t.Fatalf("drop table: %v", err)
		}
		if _, err := loadAllTasks(d.DB); err == nil {
			t.Fatal("loadAllTasks with dropped ct_task_subtasks = nil, want error")
		}
		if _, err := loadSubtaskCounts(d.DB); err == nil {
			t.Fatal("loadSubtaskCounts with dropped table = nil, want error")
		}
	})
}
