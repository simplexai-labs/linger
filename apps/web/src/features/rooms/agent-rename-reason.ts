export function getAgentRenameDisabledReason({
  currentActorId,
  createdById,
  working,
}: {
  currentActorId: string | undefined;
  createdById: string | undefined;
  working: boolean;
}): "renameOnlyCreator" | "renameWaitForAgent" | undefined {
  if (createdById === undefined) return undefined;
  if (createdById !== currentActorId) return "renameOnlyCreator";
  if (working) return "renameWaitForAgent";
  return undefined;
}
