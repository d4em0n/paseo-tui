// Match the native composer's steer behavior for the known built-in providers.
// Unknown providers, slash commands and pending approvals use durable queue.
// A direct human steer can still replace a turn if the provider refuses it;
// explicit queue is the strictly non-interrupting option.
export type SendBehavior = "steer" | "queue";
type Agent = { provider?: unknown; pendingPermissions?: unknown; capabilities?: unknown };
const knownSteeringProviders = new Set(["codex", "claude", "pi", "omp", "opencode", "mock"]);

export function chooseSendBehavior(agent: Agent | undefined, text: string, requested?: unknown, hasImages = false): SendBehavior {
  if (requested !== undefined && requested !== "steer" && requested !== "queue") {
    throw new Error("Not sent: invalid send behavior. Use Stop to interrupt an agent.");
  }
  if (requested === "queue" || hasImages || !agent || text.trimStart().startsWith("/")) return "queue";
  if (Array.isArray(agent.pendingPermissions) && agent.pendingPermissions.length) return "queue";
  const capabilities = agent.capabilities as { supportsActiveTurnSteering?: boolean } | undefined;
  if (capabilities?.supportsActiveTurnSteering === false) return "queue";
  if (capabilities?.supportsActiveTurnSteering === true ||
      (typeof agent.provider === "string" && knownSteeringProviders.has(agent.provider))) return "steer";
  return "queue";
}

export function assertSendSupported(behavior: SendBehavior, hostFeatures?: { nonAgentMessageQueue?: boolean }) {
  if (behavior === "queue" && hostFeatures?.nonAgentMessageQueue !== true) {
    throw new Error("Not sent: this Paseo host does not support non-interrupting queue. Upgrade the host to v0.18.2 or later.");
  }
}
