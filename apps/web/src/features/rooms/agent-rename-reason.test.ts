import { describe, expect, it } from "vitest";
import { getAgentRenameDisabledReason } from "./agent-rename-reason";

describe("getAgentRenameDisabledReason", () => {
  it("returns undefined while agent registration is still loading", () => {
    expect(
      getAgentRenameDisabledReason({
        currentActorId: "actor-jenny",
        createdById: undefined,
        working: false,
      }),
    ).toBeUndefined();
  });

  it("explains that only the creator can rename someone else's agent", () => {
    expect(
      getAgentRenameDisabledReason({
        currentActorId: "actor-alex",
        createdById: "actor-jenny",
        working: false,
      }),
    ).toBe("renameOnlyCreator");
  });

  it("explains to wait for the agent to finish when its room is running", () => {
    expect(
      getAgentRenameDisabledReason({
        currentActorId: "actor-jenny",
        createdById: "actor-jenny",
        working: true,
      }),
    ).toBe("renameWaitForAgent");
  });

  it("returns undefined when the creator can rename an idle agent", () => {
    expect(
      getAgentRenameDisabledReason({
        currentActorId: "actor-jenny",
        createdById: "actor-jenny",
        working: false,
      }),
    ).toBeUndefined();
  });
});
