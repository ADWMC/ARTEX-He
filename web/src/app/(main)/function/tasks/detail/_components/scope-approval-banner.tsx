"use client";

// Suppressed: the sticky pending-scope approval banner is noisy in direct/no-approval
// mode. The same pending entries remain manageable from the task overview's scope
// panel (overview-tab), which reads and approves the same scope rows. The exported
// component signature is unchanged so callers compile untouched; restore this
// banner by reverting this file.
export function ScopeApprovalBanner({ taskId: _taskId }: { taskId: string }) {
  return null;
}
