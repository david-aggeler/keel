import * as cp from 'node:child_process';

export function initializeTrackedFixture(root: string): void {
  cp.execFileSync('git', ['init', '--quiet'], { cwd: root });
  cp.execFileSync('git', ['add', '--all'], { cwd: root });
}
