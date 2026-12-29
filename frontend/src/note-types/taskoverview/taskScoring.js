// Pure task-overview config, scoring, date, and formatting helpers.

export function numberOr(value, fallback) {
    return Number.isFinite(Number(value)) ? Number(value) : fallback;
}

export function clampNumber(value, min, max, fallback) {
    const numeric = numberOr(value, fallback);
    return Math.min(max, Math.max(min, numeric));
}

export function normalizeTaskOverviewConfig(config) {
    return {
        daily_task_count: clampNumber(config.daily_task_count, 1, 50, 3),
        urgent_due_days: clampNumber(config.urgent_due_days, 0, 30, 3),
        priority_weight: numberOr(config.priority_weight, 4),
        due_urgency_weight: numberOr(config.due_urgency_weight, 6),
        difficulty_weight: numberOr(config.difficulty_weight, -1),
        fun_weight: numberOr(config.fun_weight, 0.75),
        time_estimation_weight: numberOr(config.time_estimation_weight, -0.5),
        fun_time_weight: numberOr(config.fun_time_weight, 0.1),
    };
}

export function parseTimeToMinutes(value) {
    const s = String(value || "").trim();
    if (!s) return 0;

    let remaining = s;
    let total = 0;

    const dayMatch = remaining.match(/^(\d+)d/i);
    if (dayMatch) {
        total += Number(dayMatch[1]) * 8 * 60;
        remaining = remaining.slice(dayMatch[0].length);
    }

    const hourMatch = remaining.match(/^(\d+)h/i);
    if (hourMatch) {
        total += Number(hourMatch[1]) * 60;
        remaining = remaining.slice(hourMatch[0].length);
    }

    const minuteMatch = remaining.match(/^(\d+)m/i);
    if (minuteMatch) {
        total += Number(minuteMatch[1]);
    }

    return total;
}

export function computeDueInDays(dueDate, nowFn = () => new Date()) {
    if (!dueDate) return null;
    const due = new Date(`${dueDate}T00:00:00Z`);
    if (Number.isNaN(due.getTime())) return null;
    const now = nowFn();
    const startOfToday = Date.UTC(
        now.getUTCFullYear(),
        now.getUTCMonth(),
        now.getUTCDate(),
    );
    return Math.round((due.getTime() - startOfToday) / 86400000);
}

export function computeDueUrgencyUnits(config, dueInDays) {
    if (dueInDays == null) return 0;
    if (dueInDays > config.urgent_due_days) return 0;
    return config.urgent_due_days + 1 - dueInDays;
}

export function forcedReasons(task, config, dueInDays) {
    const reasons = [];
    if (dueInDays != null && dueInDays <= config.urgent_due_days) {
        reasons.push("due_soon");
    }
    if (
        task.status === "in_progress" &&
        !task.pending_does_not_force_daily_inclusion
    ) {
        reasons.push("pending");
    }
    return reasons;
}

export function generationForceRank(task) {
    const reasons = task.generation_forced_reasons || [];
    if (reasons.includes("due_soon")) return 2;
    if (reasons.includes("pending")) return 1;
    return 0;
}

export function scoreOpenTasks(tasks, config, nowFn = () => new Date()) {
    return (tasks || [])
        .filter((task) => task.status !== "done")
        .map((task) => {
            const estimatedHours = parseTimeToMinutes(task.time_estimation) / 60;
            const dueInDays = computeDueInDays(task.due_date, nowFn);
            const generation_forced_reasons = forcedReasons(
                task,
                config,
                dueInDays,
            );
            const generation_score_breakdown = {
                due_urgency:
                    computeDueUrgencyUnits(config, dueInDays) *
                    config.due_urgency_weight,
                priority: (task.priority || 0) * config.priority_weight,
                difficulty: (task.difficulty || 0) * config.difficulty_weight,
                fun: (task.fun || 0) * config.fun_weight,
                time_estimation:
                    estimatedHours * config.time_estimation_weight,
                fun_time: estimatedHours * (task.fun || 0) * config.fun_time_weight,
                estimated_hours: estimatedHours,
                total: 0,
            };
            generation_score_breakdown.total =
                generation_score_breakdown.due_urgency +
                generation_score_breakdown.priority +
                generation_score_breakdown.difficulty +
                generation_score_breakdown.fun +
                generation_score_breakdown.time_estimation +
                generation_score_breakdown.fun_time;

            return {
                ...task,
                due_in_days: dueInDays,
                generation_forced_reasons,
                generation_score_breakdown,
                generation_score: generation_score_breakdown.total,
            };
        })
        .sort((a, b) => {
            const rankDiff = generationForceRank(b) - generationForceRank(a);
            if (rankDiff !== 0) return rankDiff;
            if (a.generation_score !== b.generation_score) {
                return b.generation_score - a.generation_score;
            }
            const dueA = a.due_in_days == null ? Number.MAX_SAFE_INTEGER : a.due_in_days;
            const dueB = b.due_in_days == null ? Number.MAX_SAFE_INTEGER : b.due_in_days;
            if (dueA !== dueB) return dueA - dueB;
            if ((a.priority || 0) !== (b.priority || 0)) {
                return (b.priority || 0) - (a.priority || 0);
            }
            return (a.note_id || 0) - (b.note_id || 0);
        });
}

export function formatHistoryDate(isoStr, nowFn = () => new Date(), locale = undefined) {
    if (!isoStr) return "";
    try {
        const d = new Date(isoStr + (isoStr.includes("Z") ? "" : "Z"));
        const now = nowFn();
        const today = now.toISOString().slice(0, 10);
        const datePart = isoStr.slice(0, 10);
        const timePart = d.toLocaleTimeString(locale, {
            hour: "2-digit",
            minute: "2-digit",
            timeZone: "UTC",
        });

        const fmt = d.toLocaleDateString(locale, {
            weekday: "short",
            month: "short",
            day: "numeric",
            timeZone: "UTC",
        });

        if (datePart === today) return `Today ${timePart} (${fmt})`;

        const yesterday = new Date(now);
        yesterday.setDate(yesterday.getDate() - 1);
        if (datePart === yesterday.toISOString().slice(0, 10)) {
            return `Yesterday ${timePart} (${fmt})`;
        }

        return `${fmt} ${timePart}`;
    } catch {
        return isoStr;
    }
}

export function forceReasonLabel(reason, urgentDueDays) {
    switch (reason) {
        case "due_soon":
            return `Due ≤ ${urgentDueDays}d`;
        case "pending":
            return "Pending";
        default:
            return reason;
    }
}

export function signedNumber(value) {
    const numeric = Number(value || 0);
    return `${numeric >= 0 ? "+" : ""}${formatScore(numeric)}`;
}

export function formatScore(value) {
    const numeric = Number(value || 0);
    return numeric.toFixed(2).replace(/\.00$/, "").replace(/(\.\d)0$/, "$1");
}

export function subtaskPercent(task) {
    if (!task.subtasks_total) return "0%";
    return (
        Math.round(((task.subtasks_done || 0) / task.subtasks_total) * 100) +
        "%"
    );
}
