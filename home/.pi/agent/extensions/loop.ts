import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";
import { StringEnum } from "@earendil-works/pi-ai";
import { Type } from "typebox";

// /loop re-sends a prompt to this session on a fixed interval, like Claude Code's
// CronCreate. Loops live only as long as the session: they are cleared on
// shutdown, /new, /resume and /fork, and never survive a restart.

const MIN_INTERVAL_MS = 30_000;
const MAX_AGE_MS = 7 * 24 * 60 * 60_000;
const UNITS: Record<string, number> = { s: 1_000, m: 60_000, h: 3_600_000 };

type Job = {
  id: number;
  prompt: string;
  everyMs: number;
  timesLeft?: number;
  expiresAt: number;
  timer: ReturnType<typeof setInterval>;
  // A tick arrived while the agent was busy; fire once it finishes.
  due: boolean;
  runs: number;
};

function parseEvery(text: string): number | undefined {
  const m = /^(\d+)\s*([smh])$/i.exec(text);
  return m ? Number(m[1]) * UNITS[m[2].toLowerCase()] : undefined;
}

function format(ms: number): string {
  if (ms % 3_600_000 === 0) return `${ms / 3_600_000}h`;
  if (ms % 60_000 === 0) return `${ms / 60_000}m`;
  return `${ms / 1_000}s`;
}

const HELP = [
  "/loop <every> [--times N] <prompt>   e.g. /loop 5m check the deploy",
  "/loop list · /loop stop [id|all]",
  "<every> is a number plus s, m or h (minimum 30s). The prompt runs now, then on",
  "every interval while this session is idle. A tick that lands mid-turn waits for",
  "the turn to end and is never queued twice. Loops stop after 7 days, after",
  "--times runs, or when the session ends. A /command or skill name works as the prompt.",
].join("\n");

export default function (pi: ExtensionAPI) {
  const jobs = new Map<number, Job>();
  let context: ExtensionContext | undefined;
  let nextId = 1;

  function render() {
    context?.ui.setStatus("loop", jobs.size ? `loop: ${jobs.size} active` : undefined);
  }

  function remove(id: number) {
    const job = jobs.get(id);
    if (!job) return false;
    clearInterval(job.timer);
    jobs.delete(id);
    render();
    return true;
  }

  function clear() {
    for (const id of [...jobs.keys()]) remove(id);
  }

  function fire(job: Job) {
    if (!jobs.has(job.id) || !context) return;
    if (Date.now() >= job.expiresAt) {
      remove(job.id);
      context.ui.notify(`Loop ${job.id} expired after 7 days.`, "info");
      return;
    }
    if (!context.isIdle() || context.hasPendingMessages()) {
      job.due = true;
      return;
    }
    job.due = false;
    job.runs++;
    pi.sendUserMessage(job.prompt, { expandPromptTemplates: true });
    if (job.timesLeft !== undefined && --job.timesLeft <= 0) {
      remove(job.id);
      context.ui.notify(`Loop ${job.id} finished its ${job.runs} runs.`, "info");
    }
  }

  // Returns the new job, or the reason it was refused.
  function create(everyMs: number, prompt: string, times: number | undefined, ctx: ExtensionContext): Job | string {
    if (everyMs < MIN_INTERVAL_MS) return "The interval must be at least 30s.";
    const id = nextId++;
    const job: Job = {
      id,
      prompt,
      everyMs,
      timesLeft: times,
      expiresAt: Date.now() + MAX_AGE_MS,
      timer: setInterval(() => fire(jobs.get(id)!), everyMs),
      due: false,
      runs: 0,
    };
    job.timer.unref();
    jobs.set(id, job);
    context = ctx;
    render();
    fire(job);
    return job;
  }

  function describe(job: Job) {
    return `${job.id}: every ${format(job.everyMs)}, ${job.runs} runs · ${job.prompt.slice(0, 80)}`;
  }

  function start(args: string, ctx: ExtensionContext) {
    const match = /^(\S+)\s+(?:--times\s+(\d+)\s+)?([\s\S]+)$/.exec(args);
    const everyMs = match && parseEvery(match[1]);
    if (!match || !everyMs) {
      ctx.ui.notify(HELP, "warning");
      return;
    }
    const times = match[2] ? Number(match[2]) : undefined;
    const job = create(everyMs, match[3].trim(), times, ctx);
    ctx.ui.notify(
      typeof job === "string" ? job : `Loop ${job.id}: every ${format(everyMs)}${times ? `, ${times} runs` : ""}. Stop with /loop stop ${job.id}.`,
      typeof job === "string" ? "warning" : "info",
    );
  }

  pi.registerCommand("loop", {
    description: "Re-run a prompt on an interval: <every> [--times N] <prompt> | list | stop [id|all]",
    getArgumentCompletions: prefix =>
      ["list", "stop", "stop all"].filter(s => s.startsWith(prefix)).map(value => ({ value, label: value })),
    handler: async (args, ctx) => {
      context = ctx;
      const input = args.trim();
      if (!input || input === "help") {
        ctx.ui.notify(HELP, "info");
      } else if (input === "list" || input === "status") {
        ctx.ui.notify(
          jobs.size
            ? [...jobs.values()].map(describe).join("\n")
            : "No loops running.",
          "info",
        );
      } else if (input === "stop" || input.startsWith("stop ")) {
        const target = input.slice(4).trim();
        if (!target || target === "all") {
          const count = jobs.size;
          clear();
          ctx.ui.notify(count ? `Stopped ${count} loop${count === 1 ? "" : "s"}.` : "No loops running.", "info");
        } else {
          ctx.ui.notify(remove(Number(target)) ? `Stopped loop ${target}.` : `No loop ${target}.`, "info");
        }
      } else {
        start(input, ctx);
      }
    },
  });


  // The same loops as a tool, so an agent can schedule itself the way Claude Code's
  // CronCreate / CronList / CronDelete do. Needed by workflows such as the
  // orchestrator's monitoring pass, which has to start its own recurring job.
  pi.registerTool({
    name: "loop",
    label: "Loop",
    description:
      "Schedule, list or cancel recurring prompts for this session. A recurring prompt is sent to this session as a user message on the interval, only while the session is idle, and ends when the session ends or after 7 days.",
    promptSnippet: "Schedule, list or cancel recurring prompts in this session",
    promptGuidelines: [
      "Use loop with action list before action create, so a recurring prompt is never registered twice.",
      "Use loop with action create to replace Claude Code's CronCreate: every is a number plus s, m or h (minimum 30s).",
    ],
    parameters: Type.Object({
      action: StringEnum(["create", "list", "delete"] as const),
      every: Type.Optional(Type.String({ description: "create: interval such as 3m, 90s or 1h" })),
      prompt: Type.Optional(Type.String({ description: "create: the prompt to send each time" })),
      times: Type.Optional(Type.Number({ description: "create: stop after this many runs" })),
      id: Type.Optional(Type.Number({ description: "delete: loop id from list" })),
    }),
    async execute(_id, params, _signal, _onUpdate, ctx) {
      const text = (value: string) => ({ content: [{ type: "text" as const, text: value }], details: {} });
      context = ctx;
      if (params.action === "list") {
        return text(jobs.size ? [...jobs.values()].map(describe).join("\n") : "No loops running.");
      }
      if (params.action === "delete") {
        if (params.id === undefined) return text("delete needs an id.");
        return text(remove(params.id) ? `Deleted loop ${params.id}.` : `No loop ${params.id}.`);
      }
      const everyMs = parseEvery((params.every ?? "").trim());
      if (!everyMs || !params.prompt?.trim()) return text("create needs every (e.g. 3m) and a prompt.");
      // The agent is mid-turn, so the first run waits for this turn to end.
      const job = create(everyMs, params.prompt.trim(), params.times, ctx);
      return text(typeof job === "string" ? job : `Created loop ${job.id}: every ${format(everyMs)}.`);
    },
  });

  pi.on("session_start", (_event, ctx) => {
    clear();
    context = ctx;
    render();
  });
  pi.on("session_shutdown", () => clear());
  pi.on("agent_end", () => {
    // Defer so Pi finishes settling the turn before the next one starts.
    setTimeout(() => {
      for (const job of jobs.values()) {
        if (!job.due) continue;
        fire(job);
        if (!job.due) break; // one turn at a time; the rest stay due
      }
    }, 0);
  });
}
