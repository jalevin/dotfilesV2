import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";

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

  function start(args: string, ctx: ExtensionContext) {
    const match = /^(\S+)\s+(?:--times\s+(\d+)\s+)?([\s\S]+)$/.exec(args);
    const everyMs = match && parseEvery(match[1]);
    if (!match || !everyMs) {
      ctx.ui.notify(HELP, "warning");
      return;
    }
    if (everyMs < MIN_INTERVAL_MS) {
      ctx.ui.notify("The interval must be at least 30s.", "warning");
      return;
    }
    const prompt = match[3].trim();
    const id = nextId++;
    const job: Job = {
      id,
      prompt,
      everyMs,
      timesLeft: match[2] ? Number(match[2]) : undefined,
      expiresAt: Date.now() + MAX_AGE_MS,
      timer: setInterval(() => fire(jobs.get(id)!), everyMs),
      due: false,
      runs: 0,
    };
    job.timer.unref();
    jobs.set(id, job);
    context = ctx;
    render();
    ctx.ui.notify(`Loop ${id}: every ${format(everyMs)}${job.timesLeft ? `, ${job.timesLeft} runs` : ""}. Stop with /loop stop ${id}.`, "info");
    fire(job);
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
            ? [...jobs.values()].map(j => `${j.id}: every ${format(j.everyMs)}, ${j.runs} runs · ${j.prompt.slice(0, 80)}`).join("\n")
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
