import {
    clampNumber,
    computeDueInDays,
    computeDueUrgencyUnits,
    forceReasonLabel,
    forcedReasons,
    formatHistoryDate,
    formatScore,
    generationForceRank,
    normalizeTaskOverviewConfig,
    numberOr,
    parseTimeToMinutes,
    scoreOpenTasks,
    signedNumber,
    subtaskPercent,
} from "../taskScoring.js";

const FIXED_NOW = new Date("2025-06-15T12:00:00Z");
const fixedClock = () => FIXED_NOW;

describe("task overview config", () => {
    it("provides the existing defaults", () => {
        expect(normalizeTaskOverviewConfig({})).toEqual({
            daily_task_count: 3,
            urgent_due_days: 3,
            priority_weight: 4,
            due_urgency_weight: 6,
            difficulty_weight: -1,
            fun_weight: 0.75,
            time_estimation_weight: -0.5,
            fun_time_weight: 0.1,
        });
    });

    it("clamps counts and falls back for non-numeric weights", () => {
        const config = normalizeTaskOverviewConfig({
            daily_task_count: 99,
            urgent_due_days: -4,
            priority_weight: "invalid",
        });
        expect(config.daily_task_count).toBe(50);
        expect(config.urgent_due_days).toBe(0);
        expect(config.priority_weight).toBe(4);

        expect(numberOr("2.5", 4)).toBe(2.5);
        expect(numberOr("invalid", 4)).toBe(4);
        expect(numberOr("", 4)).toBe(0);
        expect(clampNumber(99, 1, 50, 3)).toBe(50);
        expect(clampNumber(-2, 1, 50, 3)).toBe(1);
    });
});

describe("time and due-date helpers", () => {
    it("parses anchored day, hour, and minute durations", () => {
        expect(parseTimeToMinutes("")).toBe(0);
        expect(parseTimeToMinutes(null)).toBe(0);
        expect(parseTimeToMinutes("2h")).toBe(120);
        expect(parseTimeToMinutes("30m")).toBe(30);
        expect(parseTimeToMinutes("1h30m")).toBe(90);
        expect(parseTimeToMinutes("1d")).toBe(480);
        expect(parseTimeToMinutes("1d2h30m")).toBe(630);
        expect(parseTimeToMinutes("2H")).toBe(120);
        expect(parseTimeToMinutes(" 1h ")).toBe(60);
    });

    it("pins the existing anchored-parser edge behavior", () => {
        expect(parseTimeToMinutes("1h 30m")).toBe(60);
        expect(parseTimeToMinutes("30m1h")).toBe(30);
        expect(parseTimeToMinutes("2h1d")).toBe(120);
        expect(parseTimeToMinutes("abc2h")).toBe(0);
    });

    it("computes due days against the UTC date with an injected clock", () => {
        expect(computeDueInDays("2025-06-15", fixedClock)).toBe(0);
        expect(computeDueInDays("2025-06-16", fixedClock)).toBe(1);
        expect(computeDueInDays("2025-06-14", fixedClock)).toBe(-1);
        expect(computeDueInDays("", fixedClock)).toBeNull();
        expect(computeDueInDays("not-a-date", fixedClock)).toBeNull();

        const offsetNow = () => new Date("2025-06-15T23:30:00-05:00");
        expect(computeDueInDays("2025-06-16", offsetNow)).toBe(0);
    });

    it("reads the clock only for a present, valid due date", () => {
        let calls = 0;
        const clock = () => {
            calls += 1;
            return FIXED_NOW;
        };
        expect(computeDueInDays("", clock)).toBeNull();
        expect(computeDueInDays("invalid", clock)).toBeNull();
        expect(calls).toBe(0);
        expect(computeDueInDays("2025-06-15", clock)).toBe(0);
        expect(calls).toBe(1);
    });

    it("computes urgency and forced-inclusion reasons", () => {
        const config = { urgent_due_days: 3 };
        expect(computeDueUrgencyUnits(config, null)).toBe(0);
        expect(computeDueUrgencyUnits(config, 4)).toBe(0);
        expect(computeDueUrgencyUnits(config, 3)).toBe(1);
        expect(computeDueUrgencyUnits(config, 0)).toBe(4);
        expect(computeDueUrgencyUnits(config, -2)).toBe(6);

        expect(forcedReasons({ status: "todo" }, config, 2)).toEqual([
            "due_soon",
        ]);
        expect(forcedReasons({ status: "in_progress" }, config, null)).toEqual([
            "pending",
        ]);
        expect(
            forcedReasons(
                {
                    status: "in_progress",
                    pending_does_not_force_daily_inclusion: true,
                },
                config,
                null,
            ),
        ).toEqual([]);
        expect(
            forcedReasons({ status: "in_progress" }, config, 2),
        ).toEqual(["due_soon", "pending"]);

        expect(
            generationForceRank({
                generation_forced_reasons: ["due_soon", "pending"],
            }),
        ).toBe(2);
        expect(
            generationForceRank({ generation_forced_reasons: ["pending"] }),
        ).toBe(1);
        expect(generationForceRank({})).toBe(0);
    });
});

describe("open-task scoring", () => {
    it("calculates the existing score breakdown and excludes done tasks", () => {
        const config = normalizeTaskOverviewConfig({});
        const open = {
            note_id: 1,
            status: "todo",
            priority: 9,
            difficulty: 2,
            fun: 3,
            due_date: "2025-06-16",
            time_estimation: "2h",
        };
        const done = { ...open, note_id: 2, status: "done" };
        const tasks = [done, open];
        let clockCalls = 0;
        const clock = () => {
            clockCalls += 1;
            return FIXED_NOW;
        };

        const scored = scoreOpenTasks(tasks, config, clock);
        expect(scored).toHaveLength(1);
        expect(scored[0].note_id).toBe(1);
        expect(scored[0].due_in_days).toBe(1);
        expect(scored[0].generation_forced_reasons).toEqual(["due_soon"]);
        expect(scored[0].generation_score_breakdown).toMatchObject({
            due_urgency: 18,
            priority: 36,
            difficulty: -2,
            fun: 2.25,
            time_estimation: -1,
            estimated_hours: 2,
        });
        expect(scored[0].generation_score_breakdown.fun_time).toBeCloseTo(0.6);
        expect(scored[0].generation_score).toBeCloseTo(53.85);
        expect(clockCalls).toBe(1);
        expect(open.generation_score).toBeUndefined();
        expect(tasks).toHaveLength(2);
        expect(scoreOpenTasks(null, config, fixedClock)).toEqual([]);
    });

    it("sorts by force rank, due date, priority, and note id", () => {
        const config = {
            ...normalizeTaskOverviewConfig({}),
            urgent_due_days: 0,
            due_urgency_weight: 0,
            priority_weight: 0,
            difficulty_weight: 0,
            fun_weight: 0,
            time_estimation_weight: 0,
            fun_time_weight: 0,
        };
        const tasks = [
            { note_id: 3, status: "todo", priority: 1 },
            { note_id: 6, status: "todo", priority: 2 },
            { note_id: 1, status: "todo", priority: 2, due_date: "2025-06-16" },
            { note_id: 4, status: "in_progress", priority: 0 },
            { note_id: 2, status: "todo", priority: 2 },
            { note_id: 5, status: "todo", priority: 0, due_date: "2025-06-15" },
        ];

        expect(
            scoreOpenTasks(tasks, config, fixedClock).map((task) => task.note_id),
        ).toEqual([5, 4, 1, 2, 6, 3]);
    });
});

describe("task overview formatting", () => {
    it("formats scores, signed values, force labels, and subtask progress", () => {
        expect(formatScore(2)).toBe("2");
        expect(formatScore(2.5)).toBe("2.5");
        expect(formatScore(2.55)).toBe("2.55");
        expect(formatScore(null)).toBe("0");
        expect(signedNumber(0)).toBe("+0");
        expect(signedNumber(-1.5)).toBe("-1.5");
        expect(signedNumber(undefined)).toBe("+0");

        expect(forceReasonLabel("due_soon", 3)).toBe("Due ≤ 3d");
        expect(forceReasonLabel("pending", 3)).toBe("Pending");
        expect(forceReasonLabel("other", 3)).toBe("other");

        expect(subtaskPercent({})).toBe("0%");
        expect(subtaskPercent({ subtasks_done: 1, subtasks_total: 2 })).toBe(
            "50%",
        );
        expect(subtaskPercent({ subtasks_done: 1, subtasks_total: 3 })).toBe(
            "33%",
        );
        expect(subtaskPercent({ subtasks_done: 3, subtasks_total: 2 })).toBe(
            "150%",
        );
    });

    it("formats history dates with an injected clock and locale", () => {
        expect(formatHistoryDate("", fixedClock, "en-US")).toBe("");
        expect(
            formatHistoryDate("2025-06-15T08:30:00Z", fixedClock, "en-US"),
        ).toBe("Today 08:30 AM (Sun, Jun 15)");
        expect(
            formatHistoryDate("2025-06-14T08:30:00Z", fixedClock, "en-US"),
        ).toBe("Yesterday 08:30 AM (Sat, Jun 14)");
        expect(
            formatHistoryDate("2025-06-13T08:30:00Z", fixedClock, "en-US"),
        ).toBe("Fri, Jun 13 08:30 AM");
    });
});
