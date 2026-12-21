"use client";

// Suppressed: the global target-gate posture banner is noisy in direct/no-approval
// mode, and per-task state stays visible on each task's overview tab. The exported
// component signature is unchanged so callers compile untouched; restore this
// banner by reverting this file.
export function TargetGatePostureBanner() {
  return null;
}
