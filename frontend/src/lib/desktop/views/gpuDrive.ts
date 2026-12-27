/** Settings and telemetry returned by the authenticated GPU Drive API. */
export type DriveSnapshot = {
  AutoRetrySec: number;
  CudaRetrySec: number;
  TimeoutMS: number;
  cpu?: { process: number; container: number; cores: number };
  Mode: string;
  Device: string;
  Model: string;
  Issue: string;
  Last: number;
  gpu: string;
  cards?: Record<string, string>;
  Used: number | null;
  Total: number | null;
  Load: number | null;
  Temperature: number | null;
  kernels: number;
  ms: number;
  LatencyMS: number;
  Rate: number;
  Failures: number;
  Fallbacks: number;
  Returns: number;
  Queued: number;
  Calls: number;
};
export const driveEndpoint = '/api/v2/system/gpu-drive';
export const drivePollMs = 4000;

/** A PCI product can supply a model label, never a worker assignment. */
export function pciLabel(name: string, cards: Partial<Record<string, string>>): string {
  const product = /^NVIDIA Graphics \[([a-f0-9]{4}:[a-f0-9]{4})\]$/i.exec(name)?.[1];
  if (!product) return name;
  const label = cards[product.toLowerCase()]?.trim();
  return label === '' ? name : (label ?? name);
}
