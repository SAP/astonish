import {
  checkoutCodeGit, commitCodeGit, discardCodeGit, fetchCodeGitBranches, fetchCodeGitChanges, fetchCodeGitDiff,
  fetchCodeGitLog, fetchCodeGitShow, initCodeGit, stageCodeGit, unstageCodeGit,
  type CodeGitBranch, type CodeGitChanges, type CodeGitCommit,
} from '@/api/code'

/** Changes plus the upstream state a local source can report. */
export type GitSyncChanges = CodeGitChanges & { upstream?: string; ahead?: number; behind?: number }

/** Result of a push or pull. */
export interface GitSyncResult {
  changes: GitSyncChanges
  /** Short status text, e.g. "Pushed main to origin/main". */
  message: string
}

/**
 * Where GitPane and GitHistory get their data. Code Cloud uses the
 * `/api/code` routes (codeGitSource); the desktop app runs git on the local
 * checkout. Optional members are features only some sources offer.
 */
export interface GitDataSource {
  changes(sessionId: string): Promise<GitSyncChanges>
  diff(sessionId: string, path: string, staged: boolean): Promise<string>
  log(sessionId: string, limit?: number): Promise<CodeGitCommit[]>
  show(sessionId: string, rev: string): Promise<string>
  branches(sessionId: string): Promise<CodeGitBranch[]>
  stage(sessionId: string, paths: string[] | 'all'): Promise<GitSyncChanges>
  unstage(sessionId: string, paths: string[] | 'all'): Promise<GitSyncChanges>
  discard(sessionId: string, paths: string[]): Promise<GitSyncChanges>
  commit(sessionId: string, message: string, opts?: { all?: boolean; amend?: boolean }): Promise<GitSyncChanges>
  checkout(sessionId: string, branch: string, create?: boolean): Promise<GitSyncChanges>
  init(sessionId: string): Promise<GitSyncChanges>
  /** Pushes the current branch (publishes it when it has no upstream). */
  push?(sessionId: string): Promise<GitSyncResult>
  /** Pulls the current branch (fast-forward only). */
  pull?(sessionId: string): Promise<GitSyncResult>
}

/** The Code Cloud source: the existing `/api/code` git routes. */
export const codeGitSource: GitDataSource = {
  changes: id => fetchCodeGitChanges(id),
  diff: (id, path, staged) => fetchCodeGitDiff(id, path, staged),
  log: (id, limit) => fetchCodeGitLog(id, limit),
  show: (id, rev) => fetchCodeGitShow(id, rev),
  branches: id => fetchCodeGitBranches(id),
  stage: (id, paths) => stageCodeGit(id, paths),
  unstage: (id, paths) => unstageCodeGit(id, paths),
  discard: (id, paths) => discardCodeGit(id, paths),
  commit: (id, message, opts) => commitCodeGit(id, message, opts),
  checkout: (id, branch, create) => checkoutCodeGit(id, branch, create),
  init: id => initCodeGit(id),
}
