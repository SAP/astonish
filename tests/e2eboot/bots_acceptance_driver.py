"""Implementation for bots_acceptance.sh; stdlib only, safe to import in tests."""
import argparse
import io
import json
import os
from pathlib import Path
import queue
import re
import shlex
import shutil
import signal
import hashlib
import uuid
import subprocess
import sys
import tempfile
import threading
import time
from urllib.parse import unquote, urlsplit

ROOT = Path(__file__).resolve().parents[2]
IMAGE = "ghcr.io/sap/astonish-sandbox-base:dev"
BROWSER = ["TestBotTitleChatBrowserAcceptance", "TestBotAmbiguousTitleQuestionBrowserAcceptance",
           "TestBotThinkingRestoreBrowserAcceptance", "TestBotWorkspaceBrowserAcceptance", "TestBotScheduledWorkspaceBrowserAcceptance",
           "TestBotChatFirstWorkspaceBrowserAcceptance", "TestBotChatFirstOrderedConversationBrowserAcceptance",
           "TestBotChatFirstConversationHTTPAcceptance", "TestBotProposalRoutesStrictHTTP",
           "TestBotSourceIntakeProposalHTTPAcceptance", "TestBotSourceIntakeAdaptiveHTTP",
           "TestBotSourceIntakeTemplateHTTP",
           "TestChatChronologyHTTPAcceptance_Browser", "TestMemoryHTTPAcceptance_Browser"]
CLI = ["TestBotTitleChatPTYAcceptance", "TestBotCLIAndPTYAcceptance", "TestBotParityPTYAcceptance", "TestBotBareCodePTYAcceptance",
       "TestBotCLIExplicitIntentSubprocessAcceptance", "TestBotCLIIntentAmbiguousNameSubprocessAcceptance",
       "TestBotCLIIntentLocalGatingSubprocessAcceptance", "TestBotPTYTerminalQueries",
       "TestBotsCLIExplicitIntents", "TestBotsCLIIntentStateAndServerErrors",
       "TestBotsCLIUnknownCommandDoesNotResolve", "TestBotsStopRun", "TestBotChatFlagBoundaries"]
DAEMON_HTTP = ["TestBotAuthorizedScheduleHTTPAcceptance", "TestBotEmployeeOperationsHTTPAcceptance"]
PG = ["TestIntegrationPostgresBotEmployeeOperations", "TestIntegrationPostgresBotChatModel", "TestIntegrationPostgresBotTitleStartState",
      "TestIntegrationBotPostgresBackupRecovery", "TestIntegrationPostgresBotServicesSpendRace",
      "TestIntegrationPostgresBotServicesSpendSettlementAndCaps", "TestIntegrationPostgresBotServicesCorrection",
      "TestIntegrationPostgresBotServicesCleanup"]
GATES = ["make-test", "frontend-typecheck", "frontend-build", "frontend-lint", "make-lint",
         "browser", "daemon-http", "cli-pty", "sqlite", "postgres", "docker-home", "kubernetes-home", "spec-coverage"]
LIVE_BOTS = ["TestBotsLiveLifecycle", "TestBotsLiveKubernetesRetainedHome"]
RELEASE_SCENARIOS = {f"BOTS-{number:03d}" for number in range(1, 11)}


TITLE_CONFIRMATION_BROWSER = ["TestBotTitleChatBrowserAcceptance", "TestBotAmbiguousTitleQuestionBrowserAcceptance",
                              "TestBotThinkingRestoreBrowserAcceptance", "TestBotTitleConfirmationDockerBrowserAcceptance",
                              "TestBotTitleTeamOptionBrowserAcceptance", "TestBotTitleTeamCustomBrowserAcceptance"]
TITLE_CONFIRMATION_CASES = {
    './pkg/launcher': ['TestBotTitleConfirmationFactoryJourney'],
    './pkg/api': ['TestBotTitleConfirmationHTTPAcceptance', 'TestBotTitleConfirmationStateHTTPAcceptance', 'TestBotTitleConfirmedLaterQuestionContinuation', 'TestBotTitleStartHTTPAcceptance', 'TestBotRunStateHTTPAcceptance'],
    './pkg/daemon': ['TestBotTitleConfiguredSearchHTTP', 'TestBotInteractiveAutoHomeHTTP', 'TestBotWorkerRecordedZeroExcludesOwnerWait', 'TestBotWorkerMeteredResumeReturnsCumulativeCommitUsage'],
    './pkg/store/entstore': ['TestBotTitleConfirmationProcessRestart', 'TestBotTitlePublicResearchAdmission', 'TestInteractiveContinuationExpiredQuestion'],
}


DURABLE_PROGRESS_CASES = {
    './pkg/api': ['TestBotProgressSixHourClockAcceptance', 'TestBotProgressEmployeeHTTP',
                  'TestProgressEmployeeControllerCadence', 'TestProgressEmployeeReceiptReview',
                  'TestBotProgressRecoveryHTTP', 'TestBotProgressLifecycleHTTP',
                  'TestBotProgressRestartHTTP', 'TestBotProgressDeleteHTTP', 'TestBotProgressStateSSE',
                  'TestBotProgressSynthesisReceiptHTTP', 'TestBotProgressProcessRestartAcceptance',
                  'TestBotProgressBrowserAcceptance', 'TestBotTitleConfirmationDockerBrowserAcceptance',
                  'TestBotTitleConfirmedLaterQuestionContinuation', 'TestBotProgressReadJournalRoundTrip'],
    './pkg/daemon': ['TestBotProgressScheduledAdmissionHTTP', 'TestBotPermanentDeleteHTTP'],
    './pkg/store/entstore': ['TestBotProgressQuotaSuspension', 'TestBotProgressRollbackConcurrentAndCommit',
                            'TestBotProgressActiveTimeAcrossRecovery', 'TestBotProgressFencesAndAccounting',
                            'TestBotProgressSettlementAfterWorkAdvance', 'TestBotProgressQueuedAuthorityLoss',
                            'TestBotProgressScheduledContinuation', 'TestBotProgressControllerDurableContextRestart',
                            'TestBotProgressDurableDispatch', 'TestBotProgressSettledSuspendContinue'],
    './pkg/bot': ['TestBotProgressControllerDecisions', 'TestBotProgressControllerCorrectionAndUnsafeBoundary',
                  'TestBotProgressControllerPersistenceFailure', 'TestBotProgressBudgetCumulativeDurationAndAuthority'],
    './pkg/provider': ['TestBotProgressBudgetModelOperationTimeout'],
    './pkg/launcher': ['TestBotProgressDispatchToolWaitsForPersistedBoundary', 'TestBotProgressDispatchInteractiveNative',
                      'TestBotProgressDispatchTrustedClassification', 'TestBotProgressDispatchCancellationDrainsChild',
                      'TestBotProgressDispatchProviderFailClosed'],
    './cmd/astonish': ['TestBotProgressPTYAcceptance'],
}


DURABLE_PROGRESS_SUBTESTS = {
    './pkg/api': ['TestBotProgressProcessRestartAcceptance/settled',
                  'TestBotProgressProcessRestartAcceptance/settled-write',
                  'TestBotProgressProcessRestartAcceptance/in-flight',
                  'TestBotProgressSixHourClockAcceptance/personal',
                  'TestBotProgressSixHourClockAcceptance/team',
                  'TestBotProgressEmployeeHTTP/personal',
                  'TestBotProgressEmployeeHTTP/team',
                  'TestProgressEmployeeReceiptReview/captured',
                  'TestProgressEmployeeReceiptReview/missing',
                  'TestProgressEmployeeReceiptReview/unknown'],
}


# Mandatory tiers: no partial mode and no historical receipts.
FILE_FIRST_GATES = {
    'http': ('./pkg/api', ['TestBotFileContentPersistenceHTTP', 'TestBotFileDeliveryHTTP', 'TestBotFileFirstPublicationSSE']),
    'worker': ('./pkg/daemon', ['TestBotFileFirstWorkerHTTP']),
    'browser': ('./pkg/api', ['TestBotFileWorkspaceBrowserAcceptance']),
    'cli-pty': ('./cmd/astonish', ['TestBotFileWorkspacePTYAcceptance']),
    'docker-worker': ('./pkg/daemon', ['TestProductionBotWorkspaceDockerLive']),
    'docker-home': ('./pkg/sandbox/docker', ['TestBotHomeDockerPersistenceLive']),
    'continuity': ('./pkg/daemon', ['TestBotTaskContinuityHTTPAcceptance']),
    # Required even while public CLI backup acceptance is not implemented.
    'backup': ('./cmd/astonish', ['TestBotFileFirstBackupCLI']),
    'postgres': ('./pkg/store/entstore', ['TestBotAgentPostgresContinuityCASProjection',
                                        'TestBotAgentPostgresContinuityRestoreQuiescence',
                                        'TestBotTaskWorkspaceArchivePostgresDocker']),
    'kubernetes-home': ('./tests/e2e/bots', ['TestBotsLiveKubernetesRetainedHome']),
}
FILE_FIRST_SCOPED = {'TestBotFileContentPersistenceHTTP', 'TestBotFileFirstWorkerHTTP',
                     'TestBotFileWorkspaceBrowserAcceptance', 'TestBotFileWorkspacePTYAcceptance',
                     'TestBotAgentPostgresContinuityCASProjection', 'TestBotAgentPostgresContinuityRestoreQuiescence',
                     'TestBotTaskWorkspaceArchivePostgresDocker'}
FILE_FIRST_PG_ENV = {'ASTONISH_TEST_DSN', 'ASTONISH_BOTS_TEST_DB_ISOLATED'}
FILE_FIRST_K8S_ENV = {'KUBECONFIG', 'ASTONISH_BOTS_K8S_CONTEXT', 'ASTONISH_BOTS_K8S_ISOLATED',
                      'ASTONISH_E2E_DEDICATED', 'ASTONISH_E2E_SANDBOX_NAMESPACE',
                      'ASTONISH_E2E_CONTROL_PLANE_NAMESPACE', 'ASTONISH_E2E_HOMES_PVC'}


DEFERRED_INFRA_TIERS = frozenset({'postgres', 'kubernetes-home', 'controller-kubernetes-home'})
DEFERRED_INFRA_REASON = 'user-requested: live Kubernetes/PostgreSQL validation deferred for later user testing; NOT PASS'


def deferred_infra_record(**fields):
    return dict(fields, status='DEFERRED', reason=DEFERRED_INFRA_REASON,
                blocking=False, evidence_status='NOT PASS', errors=[], passed=[],
                fresh=False, prerequisites_verified=False)


def acceptance_scope(args):
    deferred = getattr(args, 'defer_kubernetes_postgresql', False)
    return {'profile': 'local-deferred-kubernetes-postgresql' if deferred else 'strict',
            'deferred_by': 'user-requested' if deferred else None,
            'excluded_physical_tiers': sorted(DEFERRED_INFRA_TIERS) if deferred else [],
            'full_infrastructure_acceptance': not deferred}


def file_first_env(source, tier='local'):
    allowed = {'PATH', 'HOME', 'TMPDIR', 'USER', 'LOGNAME', 'SHELL', 'LANG', 'LC_ALL', 'TERM',
               'GOROOT', 'GOPATH', 'GOCACHE', 'GOMODCACHE', 'GOPROXY', 'GONOSUMDB', 'GOPRIVATE',
               'CGO_ENABLED', 'CC', 'CXX', 'PKG_CONFIG_PATH', 'DOCKER_HOST', 'DOCKER_CONTEXT',
               'DOCKER_CONFIG', 'ASTONISH_BOT_BROWSER_PATH', 'ASTONISH_SANDBOX_IMAGE',
               'ASTONISH_BOT_HOME_TEST_LAYERS', 'ASTONISH_BOT_HOME_TEST_BASE_LAYER', 'ASTONISH_MEMORY_BROWSER_ACCEPTANCE',
               'ASTONISH_TEST_DOCKER', 'ASTONISH_TEST_TASK_CONTINUITY'}
    if tier in ('postgres', 'kubernetes-home'):
        allowed |= FILE_FIRST_PG_ENV
    if tier == 'kubernetes-home':
        allowed |= FILE_FIRST_K8S_ENV
    return {key: value for key, value in source.items() if key in allowed}


def file_first_prerequisites(env, defer_kubernetes_postgresql=False):
    """Check all required infrastructure before launching any subprocess."""
    errors = {'local': [], 'postgres': [], 'kubernetes-home': []}
    local, pg, k8s = errors.values()
    for key in ('ASTONISH_MEMORY_BROWSER_ACCEPTANCE', 'ASTONISH_TEST_DOCKER', 'ASTONISH_TEST_TASK_CONTINUITY'):
        if env.get(key) != '1':
            local.append(key + '=1 required')
    browser = env.get('ASTONISH_BOT_BROWSER_PATH', '')
    if not browser or not Path(browser).is_absolute() or not Path(browser).is_file() or not os.access(browser, os.X_OK):
        local.append('ASTONISH_BOT_BROWSER_PATH must name an absolute executable browser')
    if not env.get('ASTONISH_SANDBOX_IMAGE', '').strip():
        local.append('ASTONISH_SANDBOX_IMAGE required: existing local image, no pull')
    layers = Path(env.get('ASTONISH_BOT_HOME_TEST_LAYERS', ''))
    if not layers.is_absolute() or not (layers / '@base/rootfs/bin/sh').is_file():
        local.append('ASTONISH_BOT_HOME_TEST_LAYERS must be absolute and contain @base/rootfs/bin/sh')
    if not (ROOT / 'web/node_modules').is_dir():
        local.append('web/node_modules missing; install dependencies explicitly')
    for tool in ('go', 'npm', 'docker'):
        if not shutil.which(tool, path=env.get('PATH', '')):
            local.append(tool + ' required on PATH')
    if defer_kubernetes_postgresql:
        return {'local': local} if local else {}
    if not env.get('ASTONISH_TEST_DSN', '').strip() or env.get('ASTONISH_BOTS_TEST_DB_ISOLATED') != '1':
        pg.append('ASTONISH_TEST_DSN and ASTONISH_BOTS_TEST_DB_ISOLATED=1 required: dedicated disposable PostgreSQL')
    for key in ('ASTONISH_BOTS_K8S_ISOLATED', 'ASTONISH_E2E_DEDICATED'):
        if env.get(key) != '1':
            k8s.append(key + '=1 required')
    if not shutil.which('kubectl', path=env.get('PATH', '')):
        k8s.append('kubectl required on PATH')
    if not env.get('ASTONISH_BOTS_K8S_CONTEXT'):
        k8s.append('ASTONISH_BOTS_K8S_CONTEXT required; no implicit context')
    config = Path(env.get('KUBECONFIG', ''))
    if not config.is_absolute() or not config.is_file():
        k8s.append('KUBECONFIG must name an absolute dedicated cluster config file')
    for key in ('ASTONISH_E2E_SANDBOX_NAMESPACE', 'ASTONISH_E2E_CONTROL_PLANE_NAMESPACE'):
        ns = env.get(key, '')
        if not (key.endswith('CONTROL_PLANE_NAMESPACE') and ns == 'astonishe2e') and not re.fullmatch(r'(astonishe2e|astonish-e2e)-[a-z0-9]([-a-z0-9]*[a-z0-9])?', ns):
            k8s.append(key + ' must name an explicit dedicated acceptance namespace')
    if env.get('ASTONISH_E2E_SANDBOX_NAMESPACE') == env.get('ASTONISH_E2E_CONTROL_PLANE_NAMESPACE'):
        k8s.append('sandbox and control-plane namespaces must differ')
    if env.get('ASTONISH_E2E_HOMES_PVC', '') in ('', 'astonish-layers', 'astonish-uppers'):
        k8s.append('ASTONISH_E2E_HOMES_PVC must name an independent pre-provisioned Bound RWX claim')
    return {tier: issues for tier, issues in errors.items() if issues}


def file_first_kubernetes_probe(env):
    """Read-only probes; never switch context, provision claims or sweep resources."""
    def capture(args):
        result = subprocess.run(['kubectl'] + args, env=env, cwd=ROOT, capture_output=True, text=True, timeout=30)
        if result.returncode:
            raise OSError('dedicated Kubernetes read-only probe failed')
        return result.stdout.strip()
    context = env['ASTONISH_BOTS_K8S_CONTEXT']
    if capture(['config', 'current-context']) != context:
        return ['kubectl current-context must match ASTONISH_BOTS_K8S_CONTEXT; never switched']
    prefix = ['--context', context, '--request-timeout=15s']
    for key in ('ASTONISH_E2E_SANDBOX_NAMESPACE', 'ASTONISH_E2E_CONTROL_PLANE_NAMESPACE'):
        capture(prefix + ['get', 'namespace', env[key], '-o', 'name'])
    for claim in ('astonish-layers', 'astonish-uppers', env['ASTONISH_E2E_HOMES_PVC']):
        value = json.loads(capture(prefix + ['get', 'pvc', '-n', env['ASTONISH_E2E_SANDBOX_NAMESPACE'], claim, '-o', 'json']))
        if value.get('status', {}).get('phase') != 'Bound' or 'ReadWriteMany' not in value.get('spec', {}).get('accessModes', []):
            return ['dedicated Kubernetes PVCs must all be Bound RWX']
    return []


def file_first(args):
    source = dict(os.environ)
    env = file_first_env(source)
    report = {'schema_version': 1, 'stage': 'file-first', 'status': 'BLOCKED',
              'gates': [{'tier': tier, 'package': package, 'required': names +
                         [name + '/' + scope for name in names if name in FILE_FIRST_SCOPED for scope in ('personal', 'team')],
                         'status': 'NOT RUN', 'passed': [], 'errors': []}
                        for tier, (package, names) in FILE_FIRST_GATES.items()],
              'unverified': ['real-provider quality (controlled fixtures only)',
                             'full file-first PostgreSQL sentinel coverage beyond named integration cases',
                             'full deployed file-first workflow beyond retained-home Kubernetes case']}
    report['acceptance_scope'] = acceptance_scope(args)
    deferred = getattr(args, 'defer_kubernetes_postgresql', False)
    for gate in report['gates']:
        if deferred and gate['tier'] in DEFERRED_INFRA_TIERS:
            gate.update(deferred_infra_record())
    path = args.report
    if path is None:
        fd, name = tempfile.mkstemp(prefix='astonish-file-first-', suffix='.json')
        os.close(fd)
        path = Path(name)
    started = time.monotonic()
    try:
        errors = (file_first_prerequisites(env, defer_kubernetes_postgresql=True) if deferred
                  else file_first_prerequisites(file_first_env(source, 'kubernetes-home')))
        if errors:
            report['errors'] = errors
            for gate in report['gates']:
                if gate['status'] == 'DEFERRED':
                    continue
                issues = errors.get('local', []) + errors.get(gate['tier'], [])
                if gate['tier'] == 'kubernetes-home':
                    issues += errors.get('postgres', [])
                if issues:
                    gate.update(status='BLOCKED', errors=issues)
            return 2
        try:
            for probe in (['docker', 'info', '--format', '{{.ServerVersion}}'],
                          ['docker', 'image', 'inspect', '--format', '{{.Id}}', env['ASTONISH_SANDBOX_IMAGE']]):
                if not run(probe, env, timeout=30):
                    report['errors'] = ['physical Docker prerequisite failed']
                    return 2
            issues = [] if deferred else file_first_kubernetes_probe(file_first_env(source, 'kubernetes-home'))
            if issues:
                report['errors'] = issues
                return 2
        except (OSError, TimeoutError, subprocess.TimeoutExpired, ValueError) as error:
            report['errors'] = [redact(str(error), file_first_env(source, 'kubernetes-home'))]
            return 2
        if not run(['npm', '--prefix', 'web', 'run', 'build'], env):
            report.update(status='FAIL', errors=['Studio build failed'])
            return 1
        for gate in report['gates']:
            if gate['status'] == 'DEFERRED':
                continue
            tier, package = gate['tier'], gate['package']
            child_env = file_first_env(source, tier)
            if tier == 'postgres':
                child_env['ASTONISH_TEST_TASK_WORKSPACE'] = '1'
            if tier == 'kubernetes-home':
                child_env['ASTONISH_E2E_SANDBOX_BACKEND'] = 'k8s'
            command = go_command(package, FILE_FIRST_GATES[tier][1], {'postgres': 'integration', 'kubernetes-home': 'e2e'}.get(tier))
            if tier == 'kubernetes-home':
                command[command.index('-timeout=15m')] = '-timeout=20m'
            log_path = Path(str(path) + '.' + tier + '.jsonl')
            gate.update(command=command, log=str(log_path), fresh=True, prerequisites_verified=True)
            log = log_path.open('w')
            evidence = ConsolidationEvidence(gate['required'], log, child_env)
            try:
                ok = run(command, child_env, evidence, timeout=1500)
                package_id = 'github.com/SAP/astonish/' + package.removeprefix('./')
                required = {(package_id, name) for name in gate['required']}
                issues = evidence.errors() + ['missing exact package/test run-pass: ' + '/'.join(key)
                                              for key in sorted(required - evidence.qualified_passes)]
                issues += ['executed package/test did not finish: ' + '/'.join(key)
                           for key in sorted(evidence.qualified_runs - evidence.qualified_passes)]
                if package_id not in evidence.packages_passed:
                    issues.append('package did not finish with pass: ' + package_id)
                gate.update(status='PASS' if ok and not issues else 'FAIL', errors=issues,
                            passed=[name for pkg, name in sorted(evidence.qualified_passes) if (pkg, name) in required])
                if not ok:
                    gate['errors'].append('test subprocess or evidence validation failed')
                if tier == 'backup' and not required.intersection(evidence.qualified_runs):
                    gate.update(status='BLOCKED')
                    gate['errors'].append('TestBotFileFirstBackupCLI absent or not executable; no substitute accepted')
            except (OSError, TimeoutError, subprocess.TimeoutExpired) as error:
                gate.update(status='FAIL', errors=[redact(str(error), child_env)])
            finally:
                log.close()
                gate['log_sha256'] = hashlib.sha256(log_path.read_bytes()).hexdigest()
        statuses = {gate['status'] for gate in report['gates'] if gate['status'] != 'DEFERRED'}
        report['status'] = 'FAIL' if 'FAIL' in statuses else ('BLOCKED' if statuses != {'PASS'} else 'PASS')
        return {'PASS': 0, 'FAIL': 1, 'BLOCKED': 2}[report['status']]
    except (OSError, TimeoutError, subprocess.TimeoutExpired, KeyboardInterrupt) as error:
        report.update(status='FAIL', errors=[redact(str(error), file_first_env(source, 'kubernetes-home'))])
        return 1
    finally:
        report['elapsed_seconds'] = round(time.monotonic() - started, 3)
        report['unverified'] += [gate['tier'] for gate in report['gates'] if gate['status'] != 'PASS']
        path.write_text(json.dumps(report, indent=2) + '\n')
        print('FILE_FIRST_REPORT ' + str(path), flush=True)
        if report.get('errors'):
            print(report['status'] + ': ' + json.dumps(report['errors']), flush=True)
        for gate in report['gates']:
            print(gate['tier'] + ': ' + gate['status'], flush=True)
            for error in gate['errors']:
                print('  ' + error, flush=True)
        print('file-first: ' + report['status'] + '; named gates only, not full release certification', flush=True)


def durable_progress(args):
    """Strict fresh evidence. Never load live settings or accept historical receipts."""
    allowed = {'PATH', 'HOME', 'TMPDIR', 'USER', 'LOGNAME', 'SHELL', 'LANG', 'LC_ALL', 'TERM',
               'GOROOT', 'GOPATH', 'GOCACHE', 'GOMODCACHE', 'GOPROXY', 'GONOSUMDB', 'GOPRIVATE',
               'CGO_ENABLED', 'CC', 'CXX', 'PKG_CONFIG_PATH', 'DOCKER_HOST', 'DOCKER_CONTEXT',
               'DOCKER_CONFIG', 'ASTONISH_BOT_BROWSER_PATH', 'ASTONISH_SANDBOX_IMAGE'}
    env = {k: v for k, v in os.environ.items() if k in allowed}
    report = {'schema_version': 1, 'stage': 'durable-progress', 'status': 'BLOCKED', 'gates': [],
              'clock_boundary': 'employee controller only; real lease/auth/operation clocks',
              'unverified': ['two-hour wall-clock soak', 'real-provider quality', 'PostgreSQL concurrency',
                             'Kubernetes', 'full tool-node overlay']}
    path = args.report
    if path is None:
        fd, name = tempfile.mkstemp(prefix='astonish-durable-progress-', suffix='.json')
        os.close(fd)
        path = Path(name)
    errors = []
    for key in ('ASTONISH_MEMORY_BROWSER_ACCEPTANCE', 'ASTONISH_TEST_DOCKER'):
        if os.environ.get(key) != '1':
            errors.append(key + '=1 required')
    browser = env.get('ASTONISH_BOT_BROWSER_PATH', '')
    if not browser or not Path(browser).is_absolute() or not os.access(browser, os.X_OK):
        errors.append('ASTONISH_BOT_BROWSER_PATH must name an absolute executable browser')
    if not env.get('ASTONISH_SANDBOX_IMAGE'):
        errors.append('ASTONISH_SANDBOX_IMAGE must name an existing local image (no pull)')
    for tool in ('go', 'npm', 'docker'):
        if not shutil.which(tool, path=env.get('PATH')):
            errors.append(tool + ' required on PATH')
    if args.postgres:
        if not os.environ.get('ASTONISH_TEST_DSN') or os.environ.get('ASTONISH_BOTS_TEST_DB_ISOLATED') != '1':
            errors.append('PostgreSQL requires explicit ASTONISH_TEST_DSN and ASTONISH_BOTS_TEST_DB_ISOLATED=1')
        errors.append('durable-progress PostgreSQL concurrency tier not yet implemented')
    if args.soak or args.real_provider:
        if args.config is None:
            errors.append('optional soak/provider tier requires --config with isolated settings and finite spend limits')
        errors.append('durable-progress wall-clock/provider tier not yet implemented; no provider launched')
    started = time.monotonic()
    try:
        if errors:
            report['errors'] = errors
            for error in errors:
                print('BLOCKED: ' + error)
            return 2
        env.update(ASTONISH_MEMORY_BROWSER_ACCEPTANCE='1', ASTONISH_TEST_DOCKER='1')
        for command in (['docker', 'info', '--format', '{{.ServerVersion}}'],
                        ['docker', 'image', 'inspect', '--format', '{{.Id}}', env['ASTONISH_SANDBOX_IMAGE']]):
            if not run(command, env, timeout=30):
                report['errors'] = ['physical Docker prerequisite failed']
                return 2
        if not run(['npm', '--prefix', 'web', 'run', 'build'], env):
            report['status'] = 'FAIL'
            report['errors'] = ['Studio build failed']
            return 1
        all_passed = True
        for package, names in DURABLE_PROGRESS_CASES.items():
            required = names + DURABLE_PROGRESS_SUBTESTS.get(package, [])
            evidence = GoEvidence(required)
            passed = run(go_command(package, names), env, evidence)
            package_id = 'github.com/SAP/astonish/' + package.removeprefix('./')
            qualified = {(package_id, name) for name in required}
            missing = qualified - evidence.qualified_passes
            issues = evidence.errors() + ['missing exact package/test: ' + '/'.join(n) for n in sorted(missing)]
            if package_id not in evidence.packages_passed:
                issues.append('package did not finish with pass: ' + package_id)
            passed = passed and not issues
            all_passed = all_passed and passed
            report['gates'].append({'package': package, 'status': 'PASS' if passed else 'FAIL',
                                    'required': required, 'passed': [n for p, n in sorted(evidence.qualified_passes) if (p, n) in qualified],
                                    'errors': issues})
        report['status'] = 'PASS' if all_passed else 'FAIL'
        return 0 if all_passed else 1
    except (OSError, TimeoutError, KeyboardInterrupt) as error:
        report['status'] = 'FAIL'
        report['errors'] = [redact(str(error), env)]
        return 1
    finally:
        report['elapsed_seconds'] = round(time.monotonic() - started, 3)
        path.write_text(json.dumps(report, indent=2) + '\n')
        print('DURABLE_PROGRESS_REPORT ' + str(path), flush=True)
        print('durable-progress: ' + report['status'] + '; optional tiers remain unverified', flush=True)


def title_confirmation():
    """Fresh built clients and owned Docker Home, never production configuration."""
    # Unlike release clean_env, controlled gates must not receive provider keys.
    env = {k: v for k, v in clean_env(os.environ).items()
           if k in {'PATH', 'HOME', 'TMPDIR', 'USER', 'LOGNAME', 'SHELL', 'LANG', 'LC_ALL', 'TERM',
                    'GOROOT', 'GOPATH', 'GOCACHE', 'GOMODCACHE', 'GOPROXY', 'GONOSUMDB', 'GOPRIVATE',
                    'CGO_ENABLED', 'CC', 'CXX', 'PKG_CONFIG_PATH', 'DOCKER_HOST', 'DOCKER_CONTEXT',
                    'DOCKER_CONFIG', 'ASTONISH_BOT_BROWSER_PATH', 'ASTONISH_SANDBOX_IMAGE'}}
    errors = []
    if os.environ.get('ASTONISH_MEMORY_BROWSER_ACCEPTANCE') != '1':
        errors.append('ASTONISH_MEMORY_BROWSER_ACCEPTANCE=1 required')
    browser = env.get('ASTONISH_BOT_BROWSER_PATH', '')
    if not browser or not Path(browser).is_absolute() or not os.access(browser, os.X_OK):
        errors.append('ASTONISH_BOT_BROWSER_PATH must name an absolute executable browser')
    if not env.get('ASTONISH_SANDBOX_IMAGE'):
        errors.append('ASTONISH_SANDBOX_IMAGE must name an existing local image (no pull)')
    for tool in ('go', 'npm', 'docker'):
        if not shutil.which(tool, path=env.get('PATH')):
            errors.append(tool + ' required on PATH')
    if errors:
        for error in errors:
            print('BLOCKED: ' + error)
        return 2
    env.update(ASTONISH_MEMORY_BROWSER_ACCEPTANCE='1', ASTONISH_TEST_DOCKER='1')
    try:
        for probe in (['docker', 'info', '--format', '{{.ServerVersion}}'],
                      ['docker', 'image', 'inspect', '--format', '{{.Id}}', env['ASTONISH_SANDBOX_IMAGE']]):
            if not run(probe, env, timeout=30):
                return 2
        if not run(['npm', '--prefix', 'web', 'run', 'build'], env):
            return 1
        cases = list(TITLE_CONFIRMATION_CASES.items()) + [('./pkg/api', TITLE_CONFIRMATION_BROWSER),
                                                         ('./cmd/astonish', ['TestBotTitleChatPTYAcceptance'])]
        for package, names in cases:
            evidence = GoEvidence(names)
            if not run(go_command(package, names), env, evidence):
                return 1
            qualified = {('github.com/SAP/astonish/' + package.removeprefix('./'), name) for name in names}
            if not qualified.issubset(evidence.qualified_passes):
                print('EVIDENCE FAILURE: missing exact package/test run-pass evidence')
                return 1
    except (OSError, TimeoutError) as error:
        print('BLOCKED: ' + redact(str(error), env))
        return 2
    print('title-confirmation: personal/team built-browser answers, PTY, configured-search HTTP and controlled lifecycle passed; real Docker Home absence/provisioning/mount receipt passed. Team title admission uses production HTTP because NewBotDialog is personal-only. Two-process SQLite/authorization restart passed. Full tool-node overlay, Task files and real-provider suggestion quality/latency remain separate acceptance obligations.')
    return 0


def title_confirmation_contract():
    """No-skip, isolated loopback HTTP and compatibility evidence, not release proof."""
    cases = {
        './pkg/launcher': ['TestBotTitleConfirmationFactoryJourney'],
        './pkg/api': ['TestBotTitleConfirmationHTTPAcceptance'],
        './pkg/daemon': ['TestBotTitleConfiguredSearchHTTP', 'TestBotInteractiveAutoHomeHTTP', 'TestBotWorkerRecordedZeroExcludesOwnerWait', 'TestBotWorkerMeteredResumeReturnsCumulativeCommitUsage'],
        './pkg/store/entstore': ['TestBotTitleConfirmationProcessRestart', 'TestBotTitlePublicResearchAdmission', 'TestInteractiveContinuationExpiredQuestion'],
    }
    for package, names in cases.items():
        result = subprocess.run(['go', 'test', '-json', '-count=1', package, '-run', '^(' + '|'.join(names) + ')$'], cwd=ROOT, env=clean_env(os.environ), text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        passed = set()
        skipped = False
        for line in result.stdout.splitlines():
            try:
                event = json.loads(line)
            except ValueError:
                print(line)
                continue
            if event.get('Action') == 'skip':
                skipped = True
            if event.get('Action') == 'pass':
                passed.add(event.get('Test'))
            if event.get('Output'):
                print(event['Output'], end='')
        if result.returncode or skipped or not set(names).issubset(passed):
            return 1
    print('title-confirmation-contract: controlled production factory, HTTP and ordinary-question compatibility passed; real provider quality and physical sandbox not exercised')
    return 0


def redact(text, env):
    secrets = []
    for key, value in env.items():
        if value and any(token in key for token in ("DSN", "PASSWORD", "TOKEN", "API_KEY", "MASTER_KEY", "SECRET")):
            secrets.append(value)
            if "DSN" in key:
                try:
                    parsed = urlsplit(value)
                    secrets.extend([parsed.password or "", unquote(parsed.password or "")])
                except ValueError:
                    pass
                for quoted, plain in re.findall(r"password\s*=\s*'([^']*)'|password\s*=\s*([^\s]+)", value):
                    secrets.append(quoted or plain)
    for secret in sorted((s for s in secrets if isinstance(s, str) and s), key=len, reverse=True):
        text = text.replace(secret, "[REDACTED]")
    text = re.sub(r"(?i)(postgres(?:ql)?://)[^\s\"']+", r"\1[REDACTED]", text)
    return text


def clean_env(source):
    # Explicit allowlist: no inherited production ASTONISH_DSN/config or MAKEFLAGS/GOFLAGS.
    names = {"PATH", "HOME", "TMPDIR", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "TERM",
             "GOROOT", "GOPATH", "GOCACHE", "GOMODCACHE", "GOPROXY", "GONOSUMDB", "GOPRIVATE",
             "CGO_ENABLED", "CC", "CXX", "PKG_CONFIG_PATH", "DOCKER_HOST", "DOCKER_CONTEXT",
             "DOCKER_CONFIG", "KUBECONFIG", "ASTONISH_TEST_DSN", "ASTONISH_SANDBOX_IMAGE",
             "ASTONISH_BOT_HOME_TEST_LAYERS", "ASTONISH_E2E_SANDBOX_NAMESPACE",
             "ASTONISH_E2E_CONTROL_PLANE_NAMESPACE", "ASTONISH_E2E_DEDICATED", "ASTONISH_E2E_HOMES_PVC",
             "ASTONISH_BOT_BROWSER_PATH", "ASTONISH_MEMORY_BROWSER_PATH", "ASTONISH_STREAM_BROWSER_PATH",
             "BIFROST_API_KEY", "OPENAI_API_KEY", "GOOGLE_API_KEY", "ANTHROPIC_API_KEY",
             "ASTONISH_BOTS_K8S_CONTEXT", "ASTONISH_BOTS_K8S_ISOLATED",
             "ASTONISH_BOTS_TEST_DB_ISOLATED", "ASTONISH_PG_ACTIVATION_DISPOSABLE"}
    return {k: v for k, v in source.items() if k in names or k.startswith("ASTONISH_BOTS_LIVE_")}


def prerequisites(env, local=False):
    errors = []
    for tool in ("go", "node", "npm", "make", "golangci-lint") + (() if local else ("docker", "kubectl")):
        if not shutil.which(tool, path=env.get("PATH")):
            errors.append(tool + " must be installed on PATH")
    browser = env.get("ASTONISH_BOT_BROWSER_PATH", "")
    if not browser or not Path(browser).is_absolute() or not os.access(browser, os.X_OK):
        errors.append("ASTONISH_BOT_BROWSER_PATH must name an absolute executable browser")
    if not (ROOT / "web/node_modules").is_dir():
        errors.append("web/node_modules missing; install frontend dependencies explicitly")
    if local:
        return errors
    if env.get("ASTONISH_PG_ACTIVATION_DISPOSABLE") != "1":
        errors.append("ASTONISH_PG_ACTIVATION_DISPOSABLE=1 required for dedicated Chat-model PostgreSQL transactions")
    if env.get("ASTONISH_BOTS_TEST_DB_ISOLATED") != "1":
        errors.append("ASTONISH_BOTS_TEST_DB_ISOLATED=1 required: dedicated disposable PostgreSQL instance, never production")
    dsn = env.get("ASTONISH_TEST_DSN", "")
    if not dsn.strip():
        errors.append("ASTONISH_TEST_DSN required (isolated admin-capable PostgreSQL test DSN)")
    if env.get("ASTONISH_SANDBOX_IMAGE") != IMAGE:
        errors.append("ASTONISH_SANDBOX_IMAGE must explicitly equal " + IMAGE)
    layers = Path(env.get("ASTONISH_BOT_HOME_TEST_LAYERS", ""))
    if not layers.is_absolute() or not (layers / "@base/rootfs/bin/sh").is_file():
        errors.append("ASTONISH_BOT_HOME_TEST_LAYERS must be absolute and contain @base/rootfs/bin/sh")
    if env.get("ASTONISH_BOTS_K8S_ISOLATED") != "1":
        errors.append("ASTONISH_BOTS_K8S_ISOLATED=1 required for the pre-provisioned acceptance namespace")
    if not env.get("ASTONISH_BOTS_K8S_CONTEXT"):
        errors.append("ASTONISH_BOTS_K8S_CONTEXT required; no implicit current-context selection")
    if not env.get("ASTONISH_E2E_SANDBOX_NAMESPACE"):
        errors.append("ASTONISH_E2E_SANDBOX_NAMESPACE required; no default/shared namespace")
    if env.get("ASTONISH_E2E_DEDICATED") != "1":
        errors.append("ASTONISH_E2E_DEDICATED=1 required by the shared safety harness")
    for key in ("ASTONISH_E2E_SANDBOX_NAMESPACE", "ASTONISH_E2E_CONTROL_PLANE_NAMESPACE"):
        ns = env.get(key, "")
        if not (key.endswith("CONTROL_PLANE_NAMESPACE") and ns == "astonishe2e") and not re.fullmatch(r"(astonishe2e|astonish-e2e)-[a-z0-9]([-a-z0-9]*[a-z0-9])?", ns):
            errors.append(key + " must name an explicit dedicated acceptance namespace")
    if env.get("ASTONISH_E2E_SANDBOX_NAMESPACE") == env.get("ASTONISH_E2E_CONTROL_PLANE_NAMESPACE"):
        errors.append("sandbox and control-plane namespaces must differ")
    if not env.get("KUBECONFIG") or not Path(env["KUBECONFIG"]).is_file():
        errors.append("KUBECONFIG must name an explicit dedicated cluster config file")
    if env.get("ASTONISH_E2E_HOMES_PVC", "") in ("", "astonish-layers", "astonish-uppers"):
        errors.append("ASTONISH_E2E_HOMES_PVC must name an independent pre-provisioned Bound RWX claim")
    if not any(env.get(key) for key in ("BIFROST_API_KEY", "OPENAI_API_KEY", "GOOGLE_API_KEY", "ANTHROPIC_API_KEY")):
        errors.append("a supported provider API key is required by the live Kubernetes bootstrap")
    return errors


class GoEvidence:
    def __init__(self, required):
        self.required = set(required)
        self.passed = set()
        self.failed = []
        self.ran = set()
        self.qualified_runs = set()
        self.qualified_passes = set()
        self.packages_passed = set()

    def feed(self, line):
        try:
            event = json.loads(line)
        except (ValueError, TypeError):
            return
        if not isinstance(event, dict):
            return
        name, action = event.get("Test"), event.get("Action")
        package = event.get("Package")
        if isinstance(package, str) and package:
            key = (package, name)
            if name and action == "run":
                self.qualified_runs.add(key)
            if name and action == "pass" and key in self.qualified_runs:
                self.qualified_passes.add(key)
            if not name and action == "pass":
                self.packages_passed.add(package)
        if name and action == "run":
            self.ran.add(name)
        if name and action == "pass":
            self.passed.add(name)
        if action in ("skip", "fail"):
            self.failed.append((name or event.get("Package", "package"), action))

    def errors(self):
        errors = ["requested test did not pass: " + n for n in sorted(self.required - (self.passed & self.ran))]
        errors += ["executed test did not finish: " + n for n in sorted(self.ran - self.passed)]
        errors += [n + ": " + state for n, state in self.failed]
        if not self.ran:
            errors.append("no matching tests executed")
        return errors


def run(command, env, evidence=None, timeout=1200, cwd=ROOT):
    print("COMMAND " + redact(shlex.join([str(x) for x in command]), env), flush=True)
    process = subprocess.Popen(command, cwd=cwd, env=env, stdout=subprocess.PIPE,
                               stderr=subprocess.STDOUT, text=True, errors="replace", start_new_session=True)
    lines = queue.Queue()
    def consume():
        for line in process.stdout:
            lines.put(line)
        lines.put(None)
    threading.Thread(target=consume, daemon=True).start()
    start = time.monotonic()
    try:
        while True:
            if time.monotonic() - start > timeout:
                raise TimeoutError("gate exceeded timeout")
            try:
                line = lines.get(timeout=min(30, timeout))
            except queue.Empty:
                print("RUNNING (waiting for command output)", flush=True)
                continue
            if line is None:
                break
            if evidence:
                evidence.feed(line)
            print(redact(line.rstrip(), env), flush=True)
        code = process.wait(timeout=10)
    finally:
        if process.poll() is None:
            # Only this driver's newly created process group; never global cleanup.
            os.killpg(process.pid, signal.SIGTERM)
            try:
                process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                os.killpg(process.pid, signal.SIGKILL)
                process.wait()
        process.stdout.close()
    if evidence is not None:
        evidence.exit_code = code
    errors = evidence.errors() if evidence else []
    for error in errors:
        print("EVIDENCE FAILURE " + redact(error, env), flush=True)
    return code == 0 and not errors


def go_command(package, names, tags=None, pattern=None):
    if not names or any(not name for name in names):
        raise ValueError("a gate must require named tests; empty selectors are not acceptance")
    command = ["go", "test", "-json", "-count=1", "-p", "1", "-timeout=15m"]
    if tags:
        command += ["-tags=" + tags]
    return command + [package, "-run", pattern or "^(" + "|".join(names) + ")$"]


def sanitized_makefile(source):
    # Preserve the actual repository targets, omitting ONLY production auto-loads.
    return "\n".join(line for line in source.splitlines()
                     if line.strip() not in ("-include .env", "-include .env.local")) + "\n"


def scenario_coverage_errors(evidences, root=ROOT):
    """Fail closed on catalog gaps and require this invocation's exact Go evidence.

    report.mjs has no exported parser/JSON interface and --strict only checks
    drift, not missing scenarios. Mirror its flat catalog format here, but do
    not trust its optional historical .last-run.json or COVERS comments as proof.
    """
    try:
        catalog = (root / "tests/scenarios/bots.yaml").read_text()
        module = re.search(r"^module\s+(\S+)", (root / "go.mod").read_text(), re.M).group(1)
    except (OSError, AttributeError) as error:
        return ["cannot read Bot scenario catalog/module: " + str(error)]
    scenarios = []
    current = None
    reading_refs = False
    for line in catalog.splitlines():
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        item = re.fullmatch(r'  - id: (BOTS-\d+)', line)
        if item:
            current = {"id": item[1], "status": None, "refs": []}
            scenarios.append(current)
            reading_refs = False
        elif current is not None:
            status = re.fullmatch(r'    status: (\w+)', line)
            if status:
                current["status"] = status[1]
                reading_refs = False
            elif line.startswith("    test_refs:"):
                reading_refs = line == "    test_refs:"
                if line not in ("    test_refs:", "    test_refs: []"):
                    current["refs"].append("invalid test_refs format")
            elif reading_refs:
                ref = re.fullmatch(r'      - "([^"\n]+)"', line)
                if ref:
                    current["refs"].append(ref[1])
                else:
                    current["refs"].append("invalid test_refs format")
    errors = []
    # Count independently so malformed/removed entries cannot shrink the gate.
    ids = [scenario["id"] for scenario in scenarios]
    for missing in sorted(RELEASE_SCENARIOS - set(ids)):
        errors.append(missing + ": required scenario absent")
    if len(ids) != len(set(ids)) or len(re.findall(r"^\s+-\s+id:", catalog, re.M)) != len(ids):
        errors.append("duplicate or malformed scenario IDs")
    for scenario in scenarios:
        label = scenario["id"] + ": "
        if scenario["status"] != "covered":
            errors.append(label + "status is not covered (" + str(scenario["status"]) + ")")
        if not scenario["refs"]:
            errors.append(label + "no deployed test_refs")
        for ref in scenario["refs"]:
            match = re.fullmatch(r"(tests/e2e/[\w/-]+_test\.go)::(Test\w+(?:/[\w/-]+)?)", ref)
            if not match:
                errors.append(label + "invalid deployed test_ref: " + ref)
                continue
            file, test = match.groups()
            try:
                source = (root / file).read_text()
            except OSError:
                source = ""
            if not re.search(r"^func\s+" + re.escape(test.split('/')[0]) + r"\s*\(\s*\w+\s+\*testing\.T\s*\)", source, re.M):
                errors.append(label + "test_ref has no real Go test: " + ref)
                continue
            package = module + "/" + str(Path(file).parent)
            key = (package, test)
            if not any(key in evidence.qualified_passes and package in evidence.packages_passed
                       and not evidence.errors() for evidence in evidences):
                errors.append(label + "no current non-skipped executed evidence: " + ref)
    return errors


CONSOLIDATION_PHASES = ('baseline', 'runtime', 'storage', 'controller', 'events', 'clients', 'all')
CONSOLIDATION_BASELINE = {
    './pkg/launcher': ['TestBotEnhancedChatBaseline'],
    './pkg/api': ['TestBotTitleMandateAcknowledgementHomeHTTP', 'TestBotBudgetComposedHTTP'],
    './pkg/daemon': ['TestBotTitleConfiguredSearchHTTP', 'TestBotAuthorizedScheduleHTTPAcceptance',
                     'TestBotEmployeeOperationsHTTPAcceptance', 'TestBotWorkerPauseRecoveryAfterDatabaseReopen',
                     'TestBotWorkerResumedBudgetExhausted'],
}


# Progress manifests are deliberately smaller than the full acceptance matrix.
# Do not derive selectors from source files: deleting a test must fail evidence.
CONSOLIDATION_RUNTIME = {
    'runtime-captured-drill-tools': ('./pkg/tools', ['TestCapturedDrillStaticSnapshot']),
    'runtime-trusted-snapshot': ('./pkg/launcher', ['TestBotArtifactReviewTrustedSnapshot']),
    'runtime-kubernetes-bootstrap': ('./tests/e2eboot', [
        'TestRetainedHomeNoModelPreflight', 'TestRetainedHomeOwnership',
        'TestRetainedHomeBootstrapNoProviderOrSweep', 'TestRetainedHomeDedicatedFakeClient',
        'TestRetainedHomeDedicatedContextBeforeNetwork', 'TestRetainedHomeGenericProviderGateUnchanged',
        'TestRetainedHomeKubernetesInputs',
        'TestRetainedHomePublicRestoreCallsPlanAndRestore',
        'TestRetainedHomeRestoreOwnershipCleanupOrderSourcePreserved',
        'TestRetainedHomeRestoreCannotAdoptSource',
        'TestRetainedHomePausedSchedulesRejectsFabricatedEvidence',
        'TestRetainedHomeSQLReceiptRejectsRecreatedDatabase',
        'TestRetainedHomePublicRestoreFailureCleanupOnlyTarget',
        'TestRetainedHomeColdRestoreHasNoPlanningStub']),
    'runtime-template-wiring': ('./pkg/daemon', [
        'TestProductionBotTemplateAssemblySource', 'TestProductionBotTemplateBootstrapCapture',
        'TestProductionBotTemplateMissingBundleFailsClosed', 'TestProductionBotTemplateWiringScopedDispatch']),
    'runtime-delegate-receipts': ('./pkg/tools', [
        'TestDelegateJoinOutcomeBoundToServerChildren', 'TestDelegateTasksRealManagerRecordsJoin',
        'TestDelegateTasksRealManagerRetryRecordsJoin', 'TestDelegateRetryJoinRejectsAlteredIdentity',
        'TestDelegateJoinRequiresWholeBatchSuccess']),
    'runtime-prepared-plan': ('./pkg/launcher', [
        'TestBotPreparedPlanAnnouncementResume', 'TestBotPreparedPlanVerifierFailureResume']),
    'runtime-prepared-review': ('./pkg/api', [
        'TestBotPreparedReviewMissingEngineNeverDispatches',
        'TestBotPreparedBoundaryUnsettledRecoveryPreservesUncertainOutcome',
        'TestBotChatFailurePreservesWrappedUncertainOutcome']),
    'runtime-prepared-engine': ('./pkg/agent', [
        'TestPlanPreparedTrustedSettlementReconcilesIntent', 'TestPlanPreparedLegacyVerificationAssignsIdentity',
        'TestPlanPreparedAnnouncementRestore', 'TestPlanPreparedPublishRestartFailureEvidenceAndDuplicate',
        'TestPlanPreparedStaleBase', 'TestPlanPreparedSuspendBeforeVerifyAndUncertainRestart',
        'TestPlanPreparedSettledSaveDenialRetainsLocalEvidence', 'TestPlanPreparedConcurrentWaves',
        'TestPlanPreparedCallbackIsolation', 'TestPlanPreparedAnnouncementStableAfterCommitFailure',
        'TestPlanPreparedVerificationOnceAfterCommitFailure']),
    'runtime-prepared-store': ('./pkg/store/entstore', [
        'TestBotPreparedPlanExactApprovalPublication', 'TestBotPreparedPlanSQLiteReopen',
        'TestBotPreparedPlanApprovalRollbackAndIntegrity', 'TestBotPreparedPlanAuthorityAndUncertain']),
    'runtime-http': ('./pkg/api', ['TestStudioChatHTTPScopedRuntimeFactory',
                                  'TestStudioChatHTTPScopedAuthorityAdmission',
                                  'TestStudioChatHTTPScopedServiceCallbacks',
                                  'TestStudioChatHTTPDistillReviewCurrentAttempt',
                                  'TestStudioChatHTTPDistillManagerResetClosesState']),
    'runtime-live-authority': ('./pkg/chatruntime', [
        'TestLiveAuthorityBuildAndBindFreshMembership',
        'TestLiveAuthorityPersonalOnlyDoesNotRequireTeamMembership',
        'TestLiveAuthorityPromotionDoesNotBroadenCeilingOrBypassTeam',
        'TestLiveAuthorityMissingDependenciesFailClosed', 'TestLiveAuthoritySnapshotCannotBeRetargeted',
        'TestLiveAuthorityContextModelRechecksAtIteration',
        'TestLiveAuthorityModelPreservesBudgetCancellationAndLocal',
        'TestLiveAuthorityModelPreflightDenialClosesReads', 'TestLiveAuthorityModelPreflightReadLifetime',
        'TestLiveAuthorityDirectoryFailureAndCancellation']),
    'runtime-child-alias-leases': ('./pkg/sandbox', [
        'TestChildAliasLeasePreservesBorrowedClients', 'TestChildAliasLeaseLeavesReplacementUntouched']),
    'runtime-construction': ('./pkg/launcher', [
        'TestBotWorkflowQuestionProgressWithoutAutonomousClassifier',
        'TestChatRuntimeActualDelegateReadFreshAuthority', 'TestChatRuntimePersistedLeaseTransitions',
        'TestChatRuntimeCumulativeBudgetContinuity',
        'TestChatRuntimeDelegateAliasCleanupConcurrent', 'TestChatRuntimeDelegateCleanupJoinsBeforeAliasRemoval',
        'TestChatRuntimeLiveMembershipFreshAuthority', 'TestChatRuntimeLiveMembershipLazyMCP',
        'TestChatRuntimeLiveMembershipModelBoundary', 'TestChatRuntimeMCPExactQualifiedIdentity',
        'TestChatRuntimeContextFixture', 'TestChatRuntimeContextSynchronousCancellation',
        'TestChatRuntimeContextDerivedCancellation', 'TestChatRuntimeContextRelease',
        'TestChatRuntimeContextDeadlineAndValues', 'TestChatRuntimeContextNotification',
        'TestStudioChatRuntimeCapabilitiesHTTP', 'TestStudioChatRuntimeTemplatesHTTP',
        'TestStudioChatRuntimeRemoteMCPHTTP', 'TestStudioChatRuntimeA2AHTTP',
        'TestStudioChatRuntimeFactoryFlowContinuationHTTP',
        'TestStudioChatRuntimeFactoryFlowContinuationAcrossAttempts',
        'TestChatRuntimeScopedBrowserArtifactsAndHandoff',
        'TestStudioChatRuntimeFactoryScopedEmailTransport',
        'TestChatRuntimeScopedSchedulerAuthority', 'TestChatRuntimeScopedMemoryAuthority',
        'TestChatRuntimeScopedCredentialInjection', 'TestChatRuntimeScopedBotInjectionExactApproval',
        'TestChatRuntimeScopedDrillReportPersistence',
        'TestStudioChatRuntimeFactoryUsesSharedScopedConstructor',
        'TestChatRuntimeLazyDiscoveryScopeAndIdentity', 'TestChatRuntimeLazyAndEagerExecutableIdentity',
        'TestChatRuntimeLazyRejectsInvalidDiscovery', 'TestChatRuntimeLazyNameCollisions',
        'TestChatRuntimeBoundContextLifetime', 'TestChatRuntimeHookCannotExtendInvocationLifetime',
        'TestChatRuntimeLifetimeIntersection', 'TestChatRuntimeLifetimeLinkCleanup',
        'TestChatRuntimeConfiguredProcessAndFileExecution', 'TestChatRuntimeBrowserArtifactModeParity',
        'TestChatRuntimeConfiguredSearchProviderParity', 'TestChatRuntimeCapabilityParityConfiguredProtocols',
        'TestChatRuntimeCapabilityParityConfiguredServices', 'TestChatRuntimeCapabilityParityConfiguredPlan',
        'TestChatRuntimeRestrictedChildAuthority', 'TestChatRuntimeNestedDrillFences',
        'TestChatRuntimeNestedFlowFences', 'TestChatRuntimeFlowPreservesNarrowedChildPolicy',
        'TestChatRuntimeChildCancellationJoinedReturn',
        'TestChatRuntimeAutonomousPlanRequiresMirrorGrant',
        # Gap/denial and verifier sub-dispatch evidence, not a successful autonomous plan lifecycle.
        'TestChatRuntimeAutonomousPlanExactMirrorPregrantGap',
        'TestChatRuntimeAutonomousPlanExactVerifierGrant', 'TestChatRuntimeAutonomousPlanVerifierAuthority',
        'TestChatRuntimeCapabilityParity', 'TestChatRuntimeCapabilityParityConfiguredHTTPAndFlow', 'TestChatRuntimeResolvedComposition',
        'TestChatRuntimeCodeAuthorizationAndDelegation', 'TestChatRuntimeFlowRunnerBinding',
        'TestChatRuntimeUnscopedFlowPreservesRequestCatalog', 'TestChatRuntimeCleanupAndAdditiveHooks',
        'TestChatRuntimeRejectsUnwrappableCapability', 'TestChatRuntimeCancelledInvocationDoesNotDispatch',
        'TestChatRuntimeScopedEnginesExecuteAndDeny', 'TestChatRuntimeScopedFlowResume',
        'TestChatRuntimeScopedFlowCancellationCleanup',
        'TestChatRuntimeDirectToolsetDistillation',
        'TestChatRuntimeSharedPlanLifecycle', 'TestStudioChatRuntimeSharedPlanHTTP',
        'TestBuildChatFlowDistillerNoFallback', 'TestBuildChatFlowDistillerValidation',
        'TestBuildChatFlowDistillerDryRun',
        'TestChatRuntimeFlowDrillMissingDependenciesShadowAmbient',
        'TestChatRuntimeFlowDrillExplicitExecutionIsolation',
        'TestChatRuntimeFlowDrillMissingInputsDependencies', 'TestChatRuntimeFlowDrillUnscopedPreservesContext']),
}
CONSOLIDATION_EVENTS = {
    'events-http': ('./pkg/api', [
        'TestBotEventsHTTPAcceptance', 'TestBotHistoryStreamHTTPAcceptance',
        'TestBotCanonicalPresentationHTTPFields', 'TestBotFileFirstPublicationSSE',
        'TestBotFileContentPersistenceHTTP', 'TestBotTitleMandateAcknowledgementHomeHTTP',
        'TestBotPresentationMatrixHTTPAcceptance', 'TestBotHomePresentationMatrixHTTPAcceptance',
        'TestBotLinkedSessionRestoreProjectionHTTPAcceptance',
        'TestBotChatFirstConversationHTTPAcceptance']),
    'events-projection': ('./pkg/api', [
        'TestBotCanonicalPlanUsesSharedProgressContract', 'TestBotCanonicalSharedPresentationFields',
        'TestBotCanonicalFramesAtomicCursor', 'TestBotCanonicalFramesHiddenAndInvalidRows',
        'TestBotCanonicalSourceTextOwnership', 'TestSessionEventProjectorOrderedParity',
        'TestSessionEventProjectorReviewDoesNotTrustEmbeddedQuestion',
        'TestSessionEventProjectorHomeRunSpeechBinding', 'TestSessionEventProjectorRedactsCanonicalPayload',
        'TestSessionEventProjectorHomeSpeechRetainsProvenance',
        'TestSessionEventProjectorHomeOrdinaryADKActivity', 'TestSessionEventProjectorHomeOrdinaryADKDelegation',
        'TestBotHomeNarrativeHistoricalTelemetry']),
    'events-production-capture': ('./pkg/launcher', ['TestBotRuntimeProductionCapture']),
}
CONSOLIDATION_CLIENTS = {
    'clients-browser': ('./pkg/api', ['TestBotFileWorkspaceBrowserAcceptance',
        'TestBotConversationPresentationBrowserAcceptance', 'TestBotClientStatesSharedVisualBrowserAcceptance',
        'TestBotChatFirstOrderedConversationBrowserAcceptance', 'TestBotScheduledWorkspaceBrowserAcceptance']),
    'clients-pty': ('./cmd/astonish', [
        'TestBotParityPTYAcceptance', 'TestBotFileWorkspacePTYAcceptance',
        'TestBotProgressPTYAcceptance', 'TestBotComposerRevisionPTYAcceptance', 'TestBotCLIAndPTYAcceptance',
        'TestBotConversationPresentationPTYAcceptance']),
    'clients-terminal': ('./pkg/launcher', [
        'TestBotCanonicalWatchCursorIdentity', 'TestBotScheduledReportsMapperLiveAndReplay',
        'TestBotTranscriptSharedRendering', 'TestBotCanonicalReviewIsObservation',
        'TestBotOwnerAnswerHumanReadableOnce']),
    'clients-transport': ('./pkg/client', ['TestBotsWatchReconnectCursorAndDetach', 'TestBotsWatchForbiddenNoRetry']),
}
CONSOLIDATION_STORAGE = {
    'storage-docker': ('./pkg/sandbox/docker', [
        'TestCompiledHomeFilesNoPythonDocker', 'TestBotHomeStreamArchiveDockerLive',
        'TestBotHomeArchivePrivateWriterContentionDockerLive', 'TestBotHomeCompiledArchiveDockerLive']),
    'storage-docker-backup-cli': ('./cmd/astonish', ['TestBotFileFirstBackupCLI', 'TestBotFileFirstStoppedBackupCLI']),
    'storage-compiled-linux': ('./pkg/sandbox', [
        'TestCompiledHomeFilesProtocol', 'TestCompiledHomeFilesScopedRoots',
        'TestCompiledHomeFilesFenceAndStreamErrors', 'TestCompiledHomeFilesResidualStages',
        'TestCompiledHomeFilesCancellationProcess',
        'TestCompiledHomeFilesCrashRecoveryPreservesIndependentWriter',
        'TestCompiledHomeFilesRecoveryRejectsSpecialStages', 'TestCompiledHomeFilesPrivateRecoveryBeforeQuota',
        'TestCompiledWorkspaceStageCancellationAndRead',
        'TestCompiledWorkspaceCrashRecovery', 'TestCompiledWorkspaceRecoveryPreservesRevisionsAndReads',
        'TestCompiledWorkspaceRecoveryRejectsSpecialStages', 'TestCompiledWorkspaceRecoveryBeforeQuota',
        'TestCompiledWorkspaceRecoveryNestedWriter', 'TestCompiledWorkspaceRecoveryPreservesActiveWriter']),
    'storage-kubernetes-adapter-fixture': ('./pkg/sandbox/k8s', [
        'TestBotHomeFilesFilesystem', 'TestBotHomeFilesConfinement',
        'TestK8sRestoreGenerationArchiveAdmission',
        'TestCompiledWorkspaceUnicodeReceipt', 'TestCompiledWorkspaceJoinsRequestWriter',
        'TestCompiledWorkspaceWarmNoHelper']),
}
CONSOLIDATION_CONTROLLER = {
    'controller-launcher': ('./pkg/launcher', ['TestBotSharedSearchTargetDriftContract']),
    'controller-api': ('./pkg/api', [
        'TestBotAuthenticationEvidenceHTTPAcceptance', 'TestBotFileDeliveryHTTPNativeAuthorization',
        'TestBotContinueInteractiveRouteRequiresAuthentication', 'TestBotPlanningOwnerHTTPControls',
        'TestCapturedDrillOccurrenceExactAndNoReplay', 'TestCapturedDrillRepeatedOccurrenceConcurrentNoReplay',
        'TestBotTitleMandateAcknowledgementHomeHTTP', 'TestBotBudgetComposedHTTP',
        'TestBotTitleConfirmedLaterQuestionContinuation',
        'TestBotProgressRecoveryHTTP', 'TestBotProgressLifecycleHTTP', 'TestBotProgressRestartHTTP',
        'TestBotTitleAnswerAuthorityHTTPRegression', 'TestBotHistoryStreamHTTPAcceptance',
        'TestBotResumeNoReplayAfterEffect', 'TestBotResumeUnusedTargetDenialRestoresExactAction',
        'TestBotResumeAmbiguousConsumptionNeverRetryable', 'TestBotChatExactApprovalContinuation',
        'TestBotResumeModelPreservesExactNumbers', 'TestBotMCPApprovalCheckpointTargetBinding']),
    'controller-personal-mailbox': ('./pkg/store/entstore', ['TestPersonalSettingsBotEmailRoundTripScopeAndClear']),
    'controller-daemon': ('./pkg/daemon', [
        'TestBotConfiguredProcessAdmissionHTTP',
        'TestBotConfiguredBrowserAdmissionHTTP', 'TestBotPreparedPlanAdmissionHTTP', 'TestBotOwnerPlanConsentHTTP',
        'TestBotConfiguredServiceAdmissionHTTP', 'TestCapturedScheduledDrillDriftHTTP',
        'TestScheduledDrillApprovalHasNoCapturedChildAuthority',
        'TestAllModeDockerFixtureContract', 'TestAllModeDockerModelScript',
        'TestBotTitleConfiguredSearchHTTP', 'TestBotAuthorizedScheduleHTTPAcceptance',
        'TestBotEmployeeOperationsHTTPAcceptance', 'TestBotWorkerPauseRecoveryAfterDatabaseReopen',
        'TestBotWorkerResumedBudgetExhausted', 'TestBotFileFirstWorkerHTTP',
        'TestBotWorkerPollRecoversCrashAfterDatabaseReopen', 'TestBotWorkerPublicationIdlePollAndUncertainReplay',
        'TestProductionBotWorkerBorrowsChatResources', 'TestBotHomeSessionRecoveryPreflight',
        'TestProductionBotTemplateAssemblySource', 'TestProductionBotTemplateBootstrapCapture',
        'TestProductionBotTemplateMissingBundleFailsClosed', 'TestProductionBotTemplateWiringScopedDispatch',
        'TestBotWorkerSharedLiveAuthority', 'TestBotUncertainEffectRestartHTTPNoReplay',
        'TestBotUncertainEffectCrashHTTPNoReplay',
        'TestBotIntentHTTPWorkerDraftApprovalExactOnce', 'TestBotApproveContinueHTTPWorkerExactOnce',
        'TestBotChatConfiguredAdmissionPolicyMatrix',
        'TestBotChatConfiguredAdmissionParityHTTP', 'TestBotChatConfiguredContinuousAdmissionParityHTTP',
        'TestBotConfiguredProtocolAdmissionHTTP', 'TestBotConfiguredProtocolPolicyBoundaries',
        'TestBotConfiguredSearchOwnerResumeHTTP',
        'TestBotConfigurationProductionPolicyHTTP']),
    'controller-store': ('./pkg/store/entstore', [
        'TestEmployeeGoalExceptionDecisionContract', 'TestPausedGoalCaptureRequiresCompletionCriteria',
        'TestBotSQLiteSQLStorageLockOrderNoSessionReentry', 'TestBackupFileFirstSQLiteConcurrentRestoreArbitration',
        'TestBotPlanningDurableOwnerMode', 'TestBotRuntimeSupervisorLeaseLossCancels', 'TestBotHomeFileCommitFence',
        'TestBotApprovalResumeFenced', 'TestBotApprovalRequeueCurrentAuthority',
        'TestBotApprovalConcurrentConsumption', 'TestBotApprovalCrashRecoveryEvidence',
        'TestBotApprovalResumePreDispatchDenial', 'TestBotApproveContinueAtomic',
        'TestBotContentApprovalCodec', 'TestBotContentApprovalCorruptMissing',
        'TestBotContentApprovalSQLiteReopen',
        'TestBotProgressQueuedAuthorityLoss',
        'TestBotConfigurationPolicyTransaction', 'TestBotPolicyTeamMCPTransaction',
        'TestBotReviewedConfigurationRevokesOldGrants', 'TestBotAdaptiveConversionRollback',
        'TestBotPausedPolicyRejectsUnreviewedPolicyReplacement',
        'TestReviewedConfigurationRejectsStaleScheduleBinding',
        'TestReviewedConfigurationResumeKeepsSchedulesDisabled', 'TestBotPausedStoppedConfiguration',
        'TestBotResumeDisabledScheduleApproval', 'TestBotResumeDisabledScheduleRejectsCorruption',
        'TestBotIndependentScheduleConsent', 'TestBotScheduleTargetOnlyEnablement', 'TestBotResumeScheduleRejectsCorruption',
        'TestBotResumeScheduleRollback', 'TestBotResumeScheduleLegacyReadinessCAS',
        'TestBotAuthorizedScheduleQueuedReconciliation', 'TestBackupFileFirstRestoreGuards',
        'TestBackupFileFirstRestoreFilesBeforeSQL', 'TestBackupFileFirstRestore', 'TestBackupFileFirstMappingRunAuthorityAndOpaqueContent',
        'TestBackupFileFirstMappingIndependentOwnership', 'TestBackupFileFirstReconciliationPreservesQuiescence',
        'TestBackupFileFirstRestoreBackendNeutral',
        'TestPostgresFileFirstReceiptBinding', 'TestPostgresFileFirstReceiptReservedBeforeCreate',
        'TestPostgresFileFirstNeverAdoptsExistingOrAmbiguousCreate', 'TestPostgresFileFirstCleanupExactReceiptAndRetry',
        'TestPostgresFileFirstTenantBeforePublication', 'TestPostgresFileFirstPublicationRollbackAndAmbiguousCommit',
        'TestPostgresFileFirstTenantTransactionAndFailure', 'TestPostgresFileFirstExclusionAndGrantFailures',
        'TestPostgresFileFirstPublicCleanupReceiptRetry', 'TestPostgresFileFirstCapabilityPreflightReadOnly',
        'TestTenantGenerationRoute', 'TestTenantGenerationRouteTeamSchema', 'TestStagedPostgresOrgReceiptPreflight']),
    'controller-docker': ('./pkg/daemon', [
        'TestBotEnhancedChatNoPythonDocker', 'TestBotNewMessageDockerBetweenCallReproduction',
        'TestBotEnhancedChatTeamNoPythonDocker']),
    # Give the 692-second both-scope journey its own unchanged 15m process budget.
    'controller-docker-allmode': ('./pkg/daemon', ['TestBotAllModeRetainedSessionDocker']),
    'controller-kubernetes-home': ('./tests/e2e/bots', [
        'TestBotsLiveKubernetesRetainedHome',
        'TestBotsLiveKubernetesAllModeRetainedLifecycle',
        'TestBotsLiveKubernetesNoPythonScheduledContinuationDelegate',
        'TestBotsLiveKubernetesTeamLifecycleExactDownloads',
        'TestBotsLiveKubernetesStoppedColdBrowseBackupRestore']),
    # Keep delegated pending-question recovery separate; its own unchanged 15m budget.
    'controller-docker-delegate': ('./pkg/daemon', ['TestBotDelegatedRetainedSessionDocker']),
}
# Baseline names occur in multiple packages. Keep their child obligations qualified
# by tier rather than applying one package's children to another package.
CONSOLIDATION_CONTROLLER_SUBTESTS = {
    'controller-launcher': {
        'TestBotSharedSearchTargetDriftContract': ['model', 'provider', 'credential'],
    },
    'controller-kubernetes-home': {
        'TestBotsLiveKubernetesAllModeRetainedLifecycle': ['personal', 'team'],
        'TestBotsLiveKubernetesNoPythonScheduledContinuationDelegate': ['personal', 'team'],
    },
    'controller-docker-delegate': {
        'TestBotDelegatedRetainedSessionDocker': ['personal', 'team'],
    },
    'controller-docker-allmode': {
        'TestBotAllModeRetainedSessionDocker': ['personal', 'team'],
    },
    'controller-api': {
        'TestBotPlanningOwnerHTTPControls': ['personal', 'team'],
        'TestBotAuthenticationEvidenceHTTPAcceptance': ['oauth_capability_deny', 'local_evidence'],
        'TestBotTitleMandateAcknowledgementHomeHTTP': [scope + '/' + answer
            for scope in ('personal', 'team') for answer in ('option', 'custom')],
        'TestBotBudgetComposedHTTP': [scope + '/scheduled=' + scheduled + '/partial=' + partial
            for scope in ('personal', 'team') for scheduled in ('false', 'true')
            for partial in ('false', 'true')],
        'TestBotProgressRecoveryHTTP': ['personal', 'team'],
        'TestBotProgressLifecycleHTTP': ['personal', 'team', 'personal/lost-authority', 'team/lost-authority'],
        'TestBotProgressRestartHTTP': ['personal', 'team'],
        'TestBotTitleAnswerAuthorityHTTPRegression': [scope + '/durable=' + durable + '/' + decision
            for scope in ('personal', 'team') for durable in ('false', 'true')
            for decision in ('owner', 'foreign', 'revoked', 'mandate-revoked', 'policy-unavailable')
            if durable == 'true' or decision not in ('mandate-revoked', 'policy-unavailable')],
        'TestBotResumeNoReplayAfterEffect': ['model', 'extra-tool', 'tool-error'],
        # Empty regular intent is named #00 by Go's testing package.
        'TestBotChatExactApprovalContinuation': ['#00', 'draft_test'],
        'TestBotMCPApprovalCheckpointTargetBinding': ['same-target-once', 'changed-target-blocked'],
    },
    'controller-daemon': {
        # Each slash-delimited name is one actual t.Run; no synthetic scope/mode parents.
        'TestBotConfiguredProcessAdmissionHTTP': [scope + '/' + mode + '/' + leaf
            for scope, mode in (('personal', 'studio'), ('personal', 'interactive'), ('team', 'interactive'))
            for leaf in ('lifecycle', 'foreign-process_read', 'foreign-process_write', 'foreign-process_kill')]
            + [scope + '/scheduled-exact/' + leaf for scope in ('personal', 'team')
               for leaf in ('shell_command', 'process_read', 'process_write', 'process_kill',
                            'foreign-process_read', 'foreign-process_write', 'foreign-process_kill', 'membership-loss')],
        'TestBotConfiguredBrowserAdmissionHTTP': ['personal/studio', 'personal/interactive',
            'personal/scheduled-exact-resume', 'personal/scheduled-membership-drift',
            'team/interactive', 'team/scheduled-exact-resume', 'team/scheduled-membership-drift'],
        'TestBotPreparedPlanAdmissionHTTP': ['personal', 'team'],
        'TestBotOwnerPlanConsentHTTP': ['personal', 'team'],
        'TestBotConfiguredServiceAdmissionHTTP': [service + '/' + scope + '/' + mode
            for service in ('a2a', 'email', 'drill') for scope in ('personal', 'team')
            for mode in ('studio', 'interactive', 'scheduled-exact-resume')
            if scope == 'personal' or mode != 'studio'],
        'TestCapturedScheduledDrillDriftHTTP': [scope + '/' + variant
            for scope in ('personal', 'team') for variant in ('suite', 'tool', 'arguments', 'restricted-shell')],
        'TestBotTitleConfiguredSearchHTTP': [scope + '/missing=' + missing
             for scope in ('personal', 'team') for missing in ('false', 'true')],
        'TestBotAuthorizedScheduleHTTPAcceptance': ['personal', 'team'],
        'TestBotEmployeeOperationsHTTPAcceptance': [scope + '/' + scenario for scope in ('personal', 'team')
             for scenario in ('goal', 'task_once', 'priority_pause', 'memory_deny')],
        'TestBotWorkerPauseRecoveryAfterDatabaseReopen': ['personal', 'team'],
        'TestBotWorkerResumedBudgetExhausted': [],
        'TestBotFileFirstWorkerHTTP': ['personal', 'team'],
        'TestBotConfigurationProductionPolicyHTTP': ['personal', 'team'],
        # Real subprocess crash/reopen and loopback HTTP evidence, not physical Docker.
        # The crash worker helper is launched internally, never an acceptance selector.
        'TestBotUncertainEffectCrashHTTPNoReplay': ['personal', 'team'],
        'TestBotIntentHTTPWorkerDraftApprovalExactOnce': ['personal', 'team'],
        'TestBotApproveContinueHTTPWorkerExactOnce': ['personal', 'team'],
        # Production guard/classifier matrix: exact approval, drift, replay and
        # live fence/actor denial for every tool in both scopes; no tool transport.
        'TestBotChatConfiguredAdmissionPolicyMatrix': ['personal', 'team'] +
            [scope + '/' + tool for scope in ('personal', 'team')
             for tool in ('write_file', 'read_file', 'shell_command', 'run_flow')],
        # Seven admitted HTTP rows. Interactive retains an actual shell continuation;
        # Studio/autonomous retain actual file/read/shell/flow results. Autonomous
        # exact resume is one leaf per separate run; mandates deny shell/flow.
        # Neither the matrix nor these rows claim continuous capability parity.
        'TestBotChatConfiguredAdmissionParityHTTP': ['personal', 'team', 'personal/studio'] +
            [scope + '/' + mode for scope in ('personal', 'team')
             for mode in ('interactive', 'interactive-mandate', 'autonomous')],
        'TestBotChatConfiguredContinuousAdmissionParityHTTP': ['personal', 'team', 'personal/studio'] +
            [scope + '/' + mode for scope in ('personal', 'team')
             for mode in ('interactive', 'autonomous')],
        # Personal-only Studio plus personal/team interactive, pending search,
        # exact MCP approval/resume and stale MCP configuration rejection.
        # Fingerprint-only drift is mandatory in controller-launcher; keep the
        # full credential restore journey and both scope dispatch/extra-tool races.
        'TestBotConfiguredSearchOwnerResumeHTTP': ['personal', 'team', 'personal/credential-drift'] +
            [scope + '/' + drift + '-drift' for scope in ('personal', 'team')
             for drift in ('dispatch-credential', 'extra-tool')],
        # Keep transport/storage journeys in both scopes; shared exceptional
        # policy boundaries run in personal, with a separate no-dispatch policy gate.
        'TestBotConfiguredProtocolAdmissionHTTP': ['personal/studio',
            'personal/scheduled-exact-boundary', 'personal/scheduled-mcp-stale-config'] +
            [scope + '/' + mode for scope in ('personal', 'team')
             for mode in ('interactive', 'scheduled-mcp-exact-boundary')],
        'TestBotConfiguredProtocolPolicyBoundaries': ['mcp:configured-fixture/echo',
            'perplexity_web_search'],
        'TestBotWorkerPollRecoversCrashAfterDatabaseReopen': ['personal', 'team'],
        'TestBotWorkerPublicationIdlePollAndUncertainReplay': ['none', 'before-publication', 'transport', 'after-send'],
    },
    'controller-store': {
        'TestEmployeeGoalExceptionDecisionContract': [scope + '/' + decision
            for scope in ('personal', 'team') for decision in ('deny', 'approve', 'expiry')],
        'TestPausedGoalCaptureRequiresCompletionCriteria': ['personal', 'team'],
        'TestBotSQLiteSQLStorageLockOrderNoSessionReentry': ['personal', 'team'],
        'TestBackupFileFirstSQLiteConcurrentRestoreArbitration': ['personal', 'team'] + [
            scope + '/' + outcome for scope in ('personal', 'team')
            for outcome in ('commit', 'interrupt-sql-cleanup-retry')],
        'TestBackupFileFirstRestoreBackendNeutral': ['exact', 'interrupted-cleanup-retry', 'wrong-return', 'wrong-kind'],
        'TestPostgresFileFirstNeverAdoptsExistingOrAmbiguousCreate': ['already_exists', 'connection_lost_after_CREATE'],
        'TestPostgresFileFirstTenantBeforePublication': ['success', 'tenant_rollback'],
        'TestPostgresFileFirstPublicationRollbackAndAmbiguousCommit': ['success', 'insert-error', 'commit-error', 'target-populated'],
        'TestPostgresFileFirstTenantTransactionAndFailure': ['success', 'second-scope-error', 'commit-error', 'missing-entry'],
        'TestPostgresFileFirstExclusionAndGrantFailures': ['success', 'lock-error', 'populated', 'grant-error'],
        'TestTenantGenerationRoute': ['legacy', 'absent_canonical_row', 'published_generation', 'empty_canonical_route',
            'foreign_org', 'foreign_instance_legacy', 'foreign_generation_instance', 'unreceipted_generation',
            'wrong_generation', 'invalid_archive_digest', 'unsafe_route', 'truncated_route'],
        'TestStagedPostgresOrgReceiptPreflight': ['valid', 'nil_journal', 'foreign_instance', 'not_created', 'cleaned',
            'ready', 'zero_oid', 'unrecorded', 'wrong_oid', 'wrong_comment', 'published', 'wrong_phase'],
        'TestBotPlanningDurableOwnerMode': ['personal', 'team'],
        'TestBotResumeDisabledScheduleApproval': ['personal', 'team'],
        'TestBotResumeDisabledScheduleRejectsCorruption': [scope + '/' + scenario
            for scope in ('personal', 'team') for scenario in ('owner', 'version', 'bot', 'trigger',
                'cron', 'timezone', 'payload', 'next-run', 'missing', 'active')],
        'TestBotIndependentScheduleConsent': ['personal', 'team'],
        'TestBotScheduleTargetOnlyEnablement': ['personal', 'team'],
        'TestBotResumeScheduleRejectsCorruption': [scope + '/' + scenario
            for scope in ('personal', 'team') for scenario in ('digest', 'owner', 'bot', 'trigger', 'version',
                'cron', 'timezone', 'payload', 'missing', 'enabled', 'enabled-next', 'next-run',
                'wrong-scope', 'readiness', 'transaction-binding')],
        'TestBotResumeScheduleRollback': ['personal', 'team'],
        'TestBotResumeScheduleLegacyReadinessCAS': [scope + '/' + mode
            for scope in ('personal', 'team') for mode in ('missing-readiness', 'readiness-failed',
                'binding-changed', 'revision-changed')],
        'TestBotConfigurationPolicyTransaction': ['personal', 'team'],
        'TestBotReviewedConfigurationRevokesOldGrants': ['personal', 'team'],
        'TestBotAdaptiveConversionRollback': ['personal', 'team'],
        'TestBotPausedPolicyRejectsUnreviewedPolicyReplacement': ['personal', 'team'],
        'TestReviewedConfigurationRejectsStaleScheduleBinding': [scope + '/' + mutation
            for scope in ('personal', 'team') for mutation in ('missing', 'mode', 'version',
                'owner', 'bot', 'trigger', 'cron', 'timezone', 'flow', 'instructions', 'params')],
        'TestReviewedConfigurationResumeKeepsSchedulesDisabled': ['personal', 'team'],
        'TestBotPausedStoppedConfiguration': ['personal', 'team'] + [scope + '/' + status
            for scope in ('personal', 'team') for status in ('paused', 'stopped')],
        'TestBotRuntimeSupervisorLeaseLossCancels': ['personal', 'team'],
        'TestBotHomeFileCommitFence': [scope + '/' + mode for scope in ('personal', 'team')
            for mode in ('allowed', 'stale-lease', 'wrong-home', 'cancelled', 'callback-error')],
        'TestBotApprovalResumePreDispatchDenial': ['personal', 'team'],
        'TestBotApproveContinueAtomic': [scope + '/' + scenario for scope in ('personal', 'team')
            for scenario in ('queued', 'paused', 'expired', 'wrong-digest', 'revoked', 'rollback',
                'requeue-failure', 'stopped', 'deleted', 'changed-version', 'stale-checkpoint',
                'wrong-actor', 'changed-action', 'denied')],
        'TestBotContentApprovalCodec': ['bot', 'approval', 'run', 'version', 'digest',
            'tool', 'effect', 'target', 'spend', 'size', 'bodydigest'],
        'TestBotContentApprovalSQLiteReopen': ['personal', 'team'],
        'TestBotApprovalResumeFenced': ['personal', 'team'],
        'TestBotApprovalConcurrentConsumption': ['personal', 'team'],
        'TestBotApprovalCrashRecoveryEvidence': [scope + '/' + state
            for scope in ('personal', 'team')
            for state in ('approved-not-dispatched', 'consumed-outcome-unknown')],
        'TestBotApprovalRequeueCurrentAuthority': [scope + '/' + mode for scope in ('personal', 'team')
            for mode in ('paused', 'expired', 'revoked-membership', 'denied', 'wrong-approval', 'changed-version')],
        'TestBotProgressQueuedAuthorityLoss': [scope + '/' + mode for scope in ('personal', 'team')
            for mode in ('settled', 'pending', 'uncertain', 'wrong-binding', 'committed')],
        'TestBotAuthorizedScheduleQueuedReconciliation': [scope + '/' + operation
            for scope in ('personal', 'team') for operation in ('schedule_edit', 'schedule_pause',
                'schedule_remove', 'schedule_create', 'schedule_create/disabled-unrelated')],
        'TestBackupFileFirstRestoreGuards': ['mapping', 'reset', 'missing-backend', 'populated', 'leftover-tenant'],
        'TestBackupFileFirstRestoreFilesBeforeSQL': [kind + '/' + mode
            for kind in ('personal', 'team')
            for mode in ('exact', 'corrupt', 'truncated', 'trailing', 'close-error', 'interrupt-sql')],
        'TestBackupFileFirstRestore': ['personal', 'team'],
    },
}
CONSOLIDATION_SUBTESTS = {
    'TestCompiledHomeFilesCancellationProcess': ['abrupt=false', 'abrupt=true'],
    'TestCompiledHomeFilesRecoveryRejectsSpecialStages': ['symlink', 'hardlink', 'fifo', 'directory'],
    'TestCompiledWorkspaceCrashRecovery': ['write', 'publish'],
    'TestCompiledWorkspaceRecoveryRejectsSpecialStages': ['symlink', 'hardlink', 'fifo', 'directory', 'revision-symlink'],
    'TestBotArtifactReviewTrustedSnapshot': ['foreign-run', 'foreign-owner', 'different-path', 'corrupt'],
    'TestCapturedDrillStaticSnapshot': ['static', 'dynamic', 'retry', 'browser', 'flow', 'malformed', 'missing-classifier'],
    'TestCapturedDrillOccurrenceExactAndNoReplay': ['exact', 'arguments', 'tool', 'owner', 'revoked',
        'uncaptured', 'shell', 'shell-grant', 'cancelled', 'missing-classifier', 'late-owner', 'late-fence',
        'late-revoked', 'rebound-policy'],
    'TestRetainedHomeNoModelPreflight': ['ASTONISH_E2E_DEDICATED', 'ASTONISH_E2E_BACKEND',
        'ASTONISH_E2E_SANDBOX_BACKEND', 'ASTONISH_E2E_SANDBOX_NAMESPACE',
        'ASTONISH_E2E_CONTROL_PLANE_NAMESPACE', 'KUBECONFIG', 'ASTONISH_E2E_KUBE_CONTEXT',
        'ASTONISH_E2E_RESOURCE_OWNER', 'ASTONISH_SANDBOX_IMAGE', 'ASTONISH_E2E_HOMES_PVC',
        'ASTONISH_TEST_DSN', 'ASTONISH_E2E_POSTGRES_INSTANCE'],
    'TestRetainedHomeKubernetesInputs': ['missing-' + key for key in (
        'ASTONISH_E2E_DEDICATED', 'ASTONISH_E2E_SANDBOX_NAMESPACE',
        'ASTONISH_E2E_CONTROL_PLANE_NAMESPACE', 'KUBECONFIG', 'ASTONISH_E2E_KUBE_CONTEXT',
        'ASTONISH_SANDBOX_IMAGE', 'ASTONISH_E2E_HOMES_PVC')] + ['#00', '#01'],
    'TestProductionBotTemplateWiringScopedDispatch': [scope + '/' + mode
        for scope in ('personal', 'team') for mode in ('ordinary', 'interactive', 'autonomous')],
    'TestDelegateJoinOutcomeBoundToServerChildren': ['joined', 'wrong-child', 'wrong-batch', 'failed', 'missing', 'no-identity'],
    'TestDelegateRetryJoinRejectsAlteredIdentity': ['joined', 'forged', 'json-copy', 'child', 'batch', 'task',
        'parent', 'initial-child', 'attempt-count', 'attempt-number', 'attempt-child', 'attempt-status',
        'attempt-error', 'reordered', 'missing-attempt', 'failed', 'error', 'missing-result', 'wrong-call', 'cancelled'],
    'TestDelegateJoinRequiresWholeBatchSuccess': ['false', 'true'],
    'TestBotPreparedPlanAnnouncementResume': ['personal', 'team'],
    'TestBotPreparedPlanVerifierFailureResume': ['personal', 'team'],
    'TestBotPreparedReviewMissingEngineNeverDispatches': ['awaiting_approval', 'published'],
    'TestBotPreparedBoundaryUnsettledRecoveryPreservesUncertainOutcome': ['dispatch_started', 'uncertain'],
    'TestBotChatFailurePreservesWrappedUncertainOutcome': [
        'bot_revision_or_lease_conflict', 'context_canceled', 'context_deadline_exceeded'],
    'TestPlanPreparedPublishRestartFailureEvidenceAndDuplicate': ['0', '7'],
    'TestPlanPreparedConcurrentWaves': ['false', 'true'],
    'TestBotPreparedPlanExactApprovalPublication': ['personal', 'team'],
    'TestBotPreparedPlanSQLiteReopen': ['personal', 'team'],
    'TestBotPreparedPlanApprovalRollbackAndIntegrity': ['personal', 'team'],
    'TestBotPreparedPlanAuthorityAndUncertain': ['personal', 'team'],
    'TestChatRuntimeActualDelegateReadFreshAuthority': [scope + '/' + mode + '/' + fence
        for scope in ('personal', 'team') for mode in ('ordinary-chat', 'interactive-bot', 'autonomous-bot')
        for fence in ('none', 'membership-before-model', 'membership-before-tool', 'lease-before-model', 'lease-before-tool')
        if mode != 'ordinary-chat' or not fence.startswith('lease-')],
    # Bot leases only: ordinary Chat has no Bot run lease.
    'TestChatRuntimePersistedLeaseTransitions': [scope + '/' + mode + '/' + transition
        for scope in ('personal', 'team') for mode in ('interactive-bot', 'autonomous-bot')
        for transition in ('renewed', 'expired', 'replaced')],
    'TestChildAliasLeasePreservesBorrowedClients': ['backend', 'node-adapter'],
    'TestStudioChatHTTPScopedAuthorityAdmission': ['missing-team', 'revoked-team', 'revoked-org',
        'missing-platform', 'missing-router', 'suspended-user', 'bind-directory-unavailable'],
    'TestLiveAuthorityBuildAndBindFreshMembership': [scope + '/' + change
        for scope in ('personal', 'team')
        for change in ('user-disabled', 'org-disabled', 'org-removed', 'team-removed')],
    'TestLiveAuthorityMissingDependenciesFailClosed': [missing + '/' + fallback
        for missing in ('platform', 'router', 'both') for fallback in ('0', '1')],
    'TestLiveAuthorityContextModelRechecksAtIteration': [scope + '/' + change
        for scope in ('personal', 'team')
        for change in ('org-demoted', 'owner-demoted', 'team-demoted', 'platform-demoted', 'team-removed')],
    'TestLiveAuthorityModelPreservesBudgetCancellationAndLocal': ['false', 'true'],
    'TestChatRuntimeLiveMembershipFreshAuthority': [scope + '/' + mode + '/' + stage
        for scope in ('personal', 'team') for mode in ('ordinary-chat', 'interactive-bot', 'autonomous-bot')
        for stage in ('post-construction', 'post-discovery')],
    'TestChatRuntimeLiveMembershipLazyMCP': [scope + '/' + mode
        for scope in ('personal', 'team') for mode in ('ordinary-chat', 'interactive-bot', 'autonomous-bot')],
    'TestChatRuntimeLiveMembershipModelBoundary': [scope + '/' + mode
        for scope in ('personal', 'team') for mode in ('ordinary-chat', 'interactive-bot', 'autonomous-bot')],
    # Exact MCP grant/configuration tests currently cover autonomous Bot only.
    'TestChatRuntimeMCPExactQualifiedIdentity': [scope + '/' + scenario
        for scope in ('personal', 'team') for scenario in ('exact', 'bridge', 'exact-capacity',
            'arguments', 'command', 'server-args', 'url', 'disabled', 'env', 'server-name',
            'tool-name', 'bare-grant', 'cancelled', 'startup-config', 'startup-lease')],
    'TestChatRuntimeContextSynchronousCancellation': [source + '/' + check
        for source in ('parent', 'bound') for check in ('Err', 'Done')],
    'TestChatRuntimeContextDerivedCancellation': ['independent-lifetimes', 'same-lifetime'],
    'TestChatRuntimeContextDeadlineAndValues': ['parent', 'bound', 'expired-parent', 'expired-bound'],
    'TestChatRuntimeContextNotification': ['parent', 'bound'],
    'TestBotWorkerSharedLiveAuthority': [scope + '/' + authority
        for scope in ('personal', 'team') for authority in ('organization', 'team')],
    # Each scope includes terminal-persistence restart, rejected write replay and
    # an independently authorized receipt read; it is not a mid-effect crash test.
    'TestBotUncertainEffectRestartHTTPNoReplay': ['personal', 'team'],
    'TestChatRuntimeRestrictedChildAuthority': [scope + '/' + mode
        for scope in ('personal', 'team') for mode in ('ordinary-chat', 'interactive-bot', 'autonomous-bot')],
    # Real shared meter and file-ledger continuation; not SQL/controller resume.
    'TestChatRuntimeCumulativeBudgetContinuity': [scope + '/' + mode
        for scope in ('personal', 'team') for mode in ('ordinary-chat', 'interactive-bot', 'autonomous-bot')],
    'TestChatRuntimeChildCancellationJoinedReturn': [scope + '/' + mode
        for scope in ('personal', 'team') for mode in ('ordinary-chat', 'interactive-bot', 'autonomous-bot')],
    'TestChatRuntimeNestedDrillFences': [scope + '/' + mode + '/' + fence
        for scope in ('personal', 'team') for mode in ('ordinary-chat', 'interactive-bot', 'autonomous-bot')
        for fence in ('none', 'cancel', 'lease-revoked', 'budget')
        if mode != 'ordinary-chat' or fence in ('none', 'cancel')],
    'TestChatRuntimeNestedFlowFences': [scope + '/' + mode + '/' + fence
        for scope in ('personal', 'team') for mode in ('ordinary-chat', 'interactive-bot', 'autonomous-bot')
        for fence in ('none', 'cancel', 'lease-revoked', 'budget')
        if mode != 'ordinary-chat' or fence in ('none', 'cancel')],
    'TestChatRuntimeFlowPreservesNarrowedChildPolicy': ['personal', 'team'],
    'TestChatRuntimeAutonomousPlanExactMirrorPregrantGap': ['personal', 'team'],
    'TestChatRuntimeAutonomousPlanExactVerifierGrant': ['personal', 'team'],
    'TestChatRuntimeAutonomousPlanVerifierAuthority': ['personal', 'team'],
    'TestBotFileFirstBackupCLI': ['personal', 'team'],
    'TestBotFileFirstStoppedBackupCLI': ['personal', 'team'],
    'TestBotPresentationMatrixHTTPAcceptance': ['personal', 'team'] + [scope + '/' + scenario
        for scope in ('personal', 'team') for scenario in ('live', 'history', 'reconnect', 'revoked')],
    'TestBotHomePresentationMatrixHTTPAcceptance': ['personal', 'team'] + [scope + '/' + scenario
        for scope in ('personal', 'team') for scenario in ('live', 'history', 'reconnect', 'revoked')],
    'TestBotLinkedSessionRestoreProjectionHTTPAcceptance': ['personal', 'team'] + [scope + '/' + link
        for scope in ('personal', 'team') for link in ('linkedHome', 'linkedRun')] + [scope + '/' + link + '/' + scenario
        for scope in ('personal', 'team') for link in ('linkedHome', 'linkedRun')
        for scenario in ('empty', 'populated', 'revoked', 'uncommittedPublication', 'unavailable', 'wrongApp')],
    'TestSessionEventProjectorHomeOrdinaryADKActivity': ['write_file', 'edit_file', 'load_file'] + [
        name + '/' + result for name in ('write_file', 'edit_file', 'load_file')
        for result in ('success', 'failure')],
    'TestBotClientStatesSharedVisualBrowserAcceptance': ['personal', 'team'] + [scope + '/' + state
        for scope in ('personal', 'team') for state in (
            'loading_read_failure_retry_empty', 'disconnect_cursor_draft_busy_catchup',
            'shared_public_visual_comparison', 'Escape_existing_details',
            'scope_cancellation_no_stale_transcript', 'populated_paused_stopped_deleted')] + [
        scope + '/shared_public_visual_comparison/' + mode for scope in ('personal', 'team')
        for mode in ('ordinary_comparison', 'Bot_live_reconnect', 'Bot_restore')] + [
        'team/populated_paused_stopped_deleted/team_viewer_paused_readonly'],
    'TestBotConversationPresentationBrowserAcceptance': ['personal', 'team'],
    'TestBotConversationPresentationPTYAcceptance': ['draft', 'active', 'paused'],
    'TestBotFileWorkspaceBrowserAcceptance': ['personal', 'team'],
    'TestBotFileWorkspacePTYAcceptance': ['personal', 'team'],
    'TestBotParityPTYAcceptance': ['draft', 'active', 'paused'],
    'TestBotProgressPTYAcceptance': ['personal', 'team'],
    'TestChatRuntimeCapabilityParity': ['configured-three-mode-subset/' + scope + '/' + mode
        for scope in ('personal', 'team') for mode in ('ordinary-chat', 'interactive-bot', 'autonomous-bot')],
    'TestChatRuntimeCapabilityParityConfiguredServices': [scope + '/' + mode
        for scope in ('personal', 'team') for mode in ('ordinary-chat', 'interactive-bot', 'autonomous-bot')],
    'TestChatRuntimeCapabilityParityConfiguredPlan': [scope + '/' + mode
        for scope in ('personal', 'team') for mode in ('ordinary-chat', 'interactive-bot')],
    'TestChatRuntimeConfiguredProcessAndFileExecution': [scope + '/' + mode
        for scope in ('personal', 'team') for mode in ('ordinary-chat', 'interactive-bot', 'autonomous-bot')],
    'TestChatRuntimeBrowserArtifactModeParity': [scope + '/' + mode
        for scope in ('personal', 'team') for mode in ('ordinary-chat', 'interactive-bot', 'autonomous-bot')],
    'TestChatRuntimeConfiguredSearchProviderParity': [scope + '/' + mode
        for scope in ('personal', 'team') for mode in ('chat', 'interactive-bot', 'autonomous-bot')],
    'TestChatRuntimeCapabilityParityConfiguredProtocols': [scope + '/' + mode
        for scope in ('personal', 'team') for mode in ('ordinary-chat', 'interactive-bot', 'autonomous-bot', 'autonomous-approved')],
    'TestChatRuntimeAutonomousPlanRequiresMirrorGrant': ['personal', 'team'],
    'TestChatRuntimeCapabilityParityConfiguredHTTPAndFlow': [scope + '/' + mode
        for scope in ('personal', 'team') for mode in ('chat', 'interactive-bot', 'autonomous-bot')],
    'TestStudioChatHTTPScopedRuntimeFactory': ['success', 'construction-failure', 'missing-agent', 'missing-result', 'missing-plan'],
    'TestChatRuntimeLazyNameCollisions': ['ordinary', 'extension', 'toolset', 'direct'],
    'TestChatRuntimeHookCannotExtendInvocationLifetime': ['run', 'declaration', 'discovery'],
    'TestChatRuntimeLifetimeIntersection': [shorter + '/cancel-' + cancelled
                                           for shorter in ('caller', 'hook') for cancelled in ('caller', 'hook')],
    'TestChatRuntimeLifetimeLinkCleanup': ['run', 'declaration', 'discovery', 'flow', 'denied', 'discovery-error'],
    'TestChatRuntimeScopedEnginesExecuteAndDeny': ['run_flow', 'run_drill'],
    'TestChatRuntimeFlowDrillExplicitExecutionIsolation': ['inputs=false', 'inputs=true'],
    'TestCompiledHomeFilesFenceAndStreamErrors': ['parent', 'stage', 'target'],
    'TestCompiledHomeFilesScopedRoots': ['valid', 'k8s-owner', 'unknown-owner-prefix', 'wrong-owner',
                                       'owner-link', 'owner-hardlink', 'owner-fifo', 'data-link',
                                       'private-link', 'missing-private', 'create-private'],
}
CONSOLIDATION_BOUNDARIES = {
    'controller-launcher': 'TestBotSharedSearchTargetDriftContract model/provider/credential leaves exercise the actual shared executable target boundary before dispatch; no durable worker checkpoint restoration, HTTP approval consumption or physical compute claim',
    'controller-personal-mailbox': 'required fail-first personal mailbox persistence prerequisite: TestPersonalSettingsBotEmailRoundTripScopeAndClear; optional bot_email JSON configuration/scoped credential reference only, no secrets or mailbox content; schema/Ent expansion needs separate authorization, no production migration/deployment; failure is FAIL, never a skipped or dropped full service row',
    'runtime-captured-drill-tools': 'detached static captured suite/fingerprint and nonstatic rejection through actual shared drill handler; not live browser or full capability parity',
    'runtime-trusted-snapshot': 'production artifact reader trusted content snapshot, foreign run/owner/path and corrupt bytes rejection; not physical storage or a nonexistent launcher captured-drill test',
    'runtime-template-wiring': 'ordinary NewWiredChatAgent bootstrap capture and production helper handoff of the same template/session registries, backend and borrowed pool; shared selected-template dispatch in personal/team ordinary/interactive/autonomous modes with exact-grant, changed-argument, foreign-scope and revoked-turn denial; controlled transport/authorization, not physical isolation, scheduler lifecycle or full configured capability parity',
    'runtime-delegate-receipts': 'actual in-memory server manager joins and two-attempt retry identity integrity; manager-private non-JSON provenance attests only that admitted server tasks joined successfully, never child prose, claimed effects or artifacts; no broader grants, physical backend or full authority-matrix proof',
    'runtime-prepared-plan': 'successful autonomous prepared announce/running/verifier/mirror/Results and failed-verifier recovery in personal/team scopes through the production factory and API adapter, real file/shell dispatcher and SQLite; controlled model/guard/node transport, not HTTP routes, scheduler or physical backend acceptance',
    'runtime-prepared-review': 'missing private engine rejects awaiting-approval and published recovery before saved-leaf effects; dispatch_started/uncertain recovery and wrapped cancellation/conflict retain typed uncertainty, checkpoint and no-replay; API adapter fixture, not HTTP',
    'runtime-prepared-engine': 'shared plan engine stable candidates, settled success/failure evidence, concurrency, stale/uncertain recovery and no verifier replay; in-process engine fixtures',
    'runtime-prepared-store': 'personal/team SQLite exact approval and dispatch-intent transaction, content integrity/SQL-body exclusion, uncertain no-replay, publication idempotency and reopen; not physical retained storage or PostgreSQL',
    'clients-browser': 'built Studio isolated HTTP: mixed reviewed publication/native exact bytes, title/question/typed answer, scheduled execution journey and direct ordinary Chat/Bot live/reconnect/restore visual/state comparison; no paid model or physical retained-backend claim',
    'clients-pty': 'native PTY subprocesses over controlled HTTP, personal/team files and separate lifecycle controls',
    'clients-terminal': 'shared terminal projection and canonical reconnect fixtures',
    'clients-transport': 'authenticated HTTP watcher cursor/retry and detach checks',
    'events-http': 'authorized finite/live/reconnected HTTP projection, file publication and title-answer ordering; controlled local stores',
    'events-projection': 'canonical payload/identity/privacy fixtures; not a complete UI parity matrix',
    'events-production-capture': 'actual ChatRunner ADK/runtime journal projected through terminal mapping; controlled model',
    'controller-api': 'TestBotPlanningOwnerHTTPControls parent/personal/team require durable owner HTTP planMode, explicit false and missing/imported/unknown/stale consent rejection; source-defined platform JWT/local/OAuth evidence checks (oauth_capability_deny/local_evidence), native ticket GET/HEAD/range exact bytes with fresh membership and expiry denial, anonymous interactive-continuation rejection; isolated HTTP admission/answers/progress/history plus no-replay adapter fixture; controlled models, not physical compute',
    'controller-daemon': 'TestBotConfiguredProcessAdmissionHTTP requires its actual parent and all 28 slash-delimited rows (no synthetic scope/mode parents): personal Studio and personal/team interactive full shell/read/write/read/kill/final-read lifecycle plus foreign read/write/kill namespace denial; personal/team scheduled-exact shell/read/write/kill, foreign read/write/kill and membership-loss prove individual exact-action HTTP approval/resume, one dispatch, duplicate no-replay, fresh membership denial without consumption, and balanced borrowed cleanup; separate test-owned helper processes execute actual shared PTY tools, not continuous scheduled lifecycle or physical browser/Docker/Kubernetes; TestBotConfiguredBrowserAdmissionHTTP requires seven exact scope/mode rows: personal Studio and personal/team interactive, scheduled-exact-resume and scheduled-membership-drift; production browser_pdf and HTTP exact downloadable binary bytes through controlled CDP/process transport, exact owner resume/revocation/restoration, no replay/no host fallback and borrowed cleanup, not physical browser or independently verified effects; TestBotPreparedPlanAdmissionHTTP requires personal/team HTTP admission/decision/approve-and-continue with new fence, exact PLAN.md mirror once, denial without consumption and duplicate no-replay, not HTTP plan-selection consent or complete announcement/verifier/Results lifecycle; TestBotOwnerPlanConsentHTTP separately requires its actual parent and personal/team leaves: durable HTTP planMode admission, originating definition wait and exact approvedPlanExecution consent through continue-interactive, same run/session, fresh fence, real verifier once and persisted Results without SetApproved shortcuts; changed plan/revision/sequence and stale/completed consent 409, foreign session/missing/conflicting controls 400 and foreign owner 403 cause no verifier effect; controlled authenticated middleware/model/retained transport, not built client or physical compute; TestBotConfiguredServiceAdmissionHTTP requires all 15 actual a2a/email/drill rows: personal Studio plus personal/team interactive and scheduled-exact-resume; completed A2A five/team email two/drill five subsets do not waive the three failing personal email rows or full parent; separate controller-personal-mailbox persistence prerequisite required; TestCapturedScheduledDrillDriftHTTP requires both scopes suite/tool/arguments/restricted-shell denial; isolated HTTP worker/file-first and schedule flow plus lifecycle/shared-resource fixtures; TestBotConfiguredProtocolAdmissionHTTP executes configured loopback MCP/search/template adapters in personal Studio and personal/team interactive rows; scheduled-exact-boundary in personal proves pending-only exact search approval with zero MCP/search dispatch, while scheduled-mcp-exact-boundary proves qualified config/argument-bound HTTP approval/resume, fresh owner revocation/restoration, exactly one actual MCP HTTP execution and duplicate no-replay; scheduled-mcp-stale-config rejects changed executable configuration without node dispatch or approval consumption; TestBotConfiguredSearchOwnerResumeHTTP separately retains seven durable worker rows: both scopes normal/dispatch-time credential drift/extra-tool denial plus personal search owner restoration at stable Bot version; unchanged exact arguments/checkpoint, zero dispatch/consumption during denial, fresh lease retry and one configured provider HTTP execution; model/provider/credential target-boundary replacement is independently mandatory in controller-launcher; extra-tool drift denies post-resume actions with no replay; changed Bot version rejection remains mandatory in controller-store; not continuous scheduled MCP/search execution; not physical compute',
    'controller-store': 'TestBotPlanningDurableOwnerMode parent/personal/team require durable private owner mode, new-turn noninheritance, same-run explicit false, mode-bound idempotency and foreign/missing/stale/imported consent denial; temporary SQLite lease/approval/queued-authority and new-format restore guards; not physical restore ordering',
    'controller-docker': 'opt-in physical personal and team default-layer no-Python success, exact retained-byte recovery after eviction, stopped-compute read, 24 total/8 per-key hydration-open limits and 15s controlled overhead limit; no all-mode or live Kubernetes claim',
    'controller-docker-allmode': 'opt-in physical personal/team unchanged default-template no-Python title/answer, shared read_file, scheduled execution, compute eviction and original-session same-run continuation, real delegate child transcripts with exact 165-byte content and cold HTTP browse/download/run inspection without GET-triggered work; controlled model, not live Kubernetes or full capability/authority parity',
    'runtime-kubernetes-bootstrap': 'pure no-model input and ownership rejection, fake-client read-only preflight and mismatched-context checks; generic provider gate unchanged; not live Kubernetes or database evidence',
    'controller-kubernetes-home': 'dedicated no-model physical retained-home plus source-defined all-mode personal/team lifecycle, no-Python scheduled/continuation/delegate, team exact HTTP downloads and stopped cold browse/backup-restore; five actual parents and four scope leaves, never synthetic team/cold leaves; requires twelve explicit inputs, positively owned namespaces/independent Bound RWX claims and fresh owned exact logs; no provider configuration or sweeps; compilation/fake clients are not physical evidence; backend-neutral SQLite and fully wired PostgreSQL staged file-first importer have mandatory controller-store unit dependencies, not physical certification; ColdBackupRestore now calls retainedHomePublicRestore (PlanPlatformRestore then RestorePlatformBackup) on newRetainedHomeRestoreSQL with retainedHomeRestoreOwner; independent PostgreSQL target and exact OID/comment/generation cleanup, reopened routing, paused schedules, fresh Home ownership and exact stopped HTTP bytes are source present; seven mandatory runtime-kubernetes-bootstrap restore safety helpers are NONPHYSICAL and never replace the live scenario; physical inputs remain absent',
    'controller-docker-delegate': 'opt-in physical personal/team unchanged default-template no-Python question-only lazy compute, original retained-session recovery, authenticated restricted delegate exact 165-byte child transcript and genuine final pending ask_user card after progress checkpoint; controlled model, not live Kubernetes or complete three-mode authority/capability parity',
    'runtime-http': 'real isolated POST /api/studio/chat and SSE; controlled model, not deployed UI',
    'runtime-live-authority': 'temporary SQLite live membership and role-ceiling checks at input binding/model iteration, forwarded model-preflight support and read lifetime closure on denial/cancellation/provider dispatch; controlled provider, no physical compute',
    'runtime-child-alias-leases': 'optional alias-only lease release in controlled backend/node-adapter pools; borrowed owner/sibling and replacement preservation, not physical backend lifecycle',
    'runtime-construction': 'shared scoped constructor/catalog/dispatch, configured process/file execution through a separate helper process and browser artifact mode parity through controlled CDP, actual delegated read and request-owned joined alias cleanup, persisted SQLite lease renewal/expiry/replacement, cumulative shared model/search/delegate/tool accounting with file-ledger restore and exhausted-budget denial, live membership, exact MCP identity and cancellation fixtures; controlled model/node transport, not physical backend parity or SQL/controller budget resume; successful prepared autonomous lifecycle is required separately by runtime-prepared-plan',
    'storage-docker-backup-cli': 'public CLI personal/team SQLite backup/verify/restore with detached and stopped Chat compute, failure cleanup/retry and exact reopened HTTP bytes; not cross-backend backup',
    'storage-docker': 'physical Docker retained files and compiled archive transports; not full storage acceptance',
    'storage-compiled-linux': 'compiled Linux root protocol fixtures; not physical Kubernetes',
    'storage-kubernetes-adapter-fixture': 'Kubernetes adapter with fake API and external compiled node binary; NOT live Kubernetes',
}
# Required acceptance descriptions. These are obligations, not unconditional
# blockers: fresh exact scenario evidence can discharge a wired requirement.
CONSOLIDATION_REMAINING = {
    'clients': {
        'clients-all-mode-conversation': 'built Studio and native PTY full title-answer-tools-schedule-delivery journey across modes, paused/viewer/error/disconnect states; workspace-only fixtures are not complete conversation acceptance',
        'clients-shared-visual-parity': 'prove one ordered Chat/Bot visual source for tools/delegates/plans/artifacts/errors in live and restored modes without blanket Home tool suppression',
    },
    'events': {
        'events-full-presentation-matrix': 'complete shared Chat/Bot live/history/reconnect matrix including partial streaming, concurrent tools, interleaved delegation, plans and reviewed delivery; direct ADK Home file/delegation and historical telemetry regressions plus a mixed Home HTTP live/history/reconnect scenario are required',
        'events-linked-session-restore': 'prove Bot-linked ordinary session restore uses the same ordered public projection and authority across all modes',
    },
    'controller': {
        'controller-all-mode-no-python': 'combined scheduled/autonomous/continuation/delegate execution with actual shared tools and retained session reuse/recovery without overlay Python across all modes on Docker AND live Kubernetes',
        'controller-team-physical': 'physical team-scoped controller/Home lifecycle and identical downloadable bytes on Docker AND live Kubernetes; the named Docker team no-Python test is only the Docker half',
        'controller-cold-cross-backend': 'stopped-compute browse/download and cold backup/restore on Docker AND live Kubernetes without GET provisioning or run startup, paused schedules and fresh ownership',
        'controller-authority-matrix': 'complete three-mode personal/team fresh membership/lease/budget/exact approval/child-authority and uncertain-effect no-replay matrix; named denial fixtures are only a subset',
    },
    'runtime': {
        'three-mode-capability-parity': 'ordinary Chat, interactive Bot and scheduler/autonomous Bot: identical configured file/shell/process/search/browser/MCP/A2A/flow/drill/email/plan/template execution',
        'runtime-authority-matrix': 'personal/team scopes, fresh membership/lease checks, exact approvals, budgets, child authority, denial and uncertain-effect no-replay across all three modes',
        'runtime-lazy-session-lifecycle': 'question without compute; first tool creates one session; user/scheduled/continuation/delegate reuse, eviction and retained recovery on Docker AND live Kubernetes',
        'runtime-production-wiring': 'complete production composition, prompt/accounting/cleanup hooks and no host fallback with actual configured external capability fixtures',
    },
    'storage': {
        'storage-live-kubernetes': 'dedicated live Kubernetes: scoped UID/mount binding, one session, zero warm helper creations, cancellation/reaping, idle recreate and byte recovery; adapter fixtures are not cluster evidence',
        'storage-offline-backup-restore': 'stopped-compute browse/download and cold backup/restore using owned attachments, no GET provisioning or Bot run; files-before-SQL, paused schedules, exact new-format bytes on both backends',
        'storage-ordinary-chat-tool-parity': 'actual shared Chat filesystem tools in all Bot modes without overlay Python; unchanged schemas, no internal storage tools exposed to model',
        'storage-fences-and-transport-matrix': 'complete cross-backend no-follow/no-cross-mount links/FIFO/bind-mount, regular single-link, digest/size/quota/range, staged/fsynced CAS/create-only/no-replace, stale target/UID/purge/admission/commit denial and ambiguous no-replay matrix',
        'storage-cancel-stream-lifecycle': 'complete remote termination/reaping and joined streams, interrupted read/write/archive, nested commit reads without deadlock, target resolution outside SQL and no session repository reentry',
        'storage-durable-data-matrix': 'file-first refs, SQL-body exclusion, compact disk memory, revisions, independent templates, missing/corrupt files, authorization and test-owned cleanup on Docker AND live Kubernetes',
        'storage-complete-compiled-implementation': 'all remaining workspace/archive consumers and offline paths exercised through compiled implementation, exact new-format bytes across restore, unchanged untrusted scratch execution',
    },
}


class ConsolidationEvidence(GoEvidence):
    """Exact package evidence plus bounded diagnostic markers and an owned log."""
    def __init__(self, required, log, env):
        super().__init__(required)
        self.log, self.env = log, env
        self.diagnosed = False
        self.finished_failure = False
        self.malformed = False
        self.qualified_skips = set()
        self.qualified_failures = set()
        self.no_test_packages = set()

    def errors(self):
        return super().errors() + (['malformed Go JSON evidence'] if self.malformed else [])

    def feed(self, line):
        self.log.write(redact(line, self.env))
        self.log.flush()
        try:
            event = json.loads(line)
        except (ValueError, TypeError):
            self.malformed = True
            return
        if (not isinstance(event, dict) or not isinstance(event.get('Package'), str)
                or not event['Package'] or event.get('Action') not in
                    ('start', 'run', 'pause', 'cont', 'pass', 'bench', 'fail', 'output', 'skip',
                     'build-output', 'build-fail')
                or ('Test' in event and not isinstance(event['Test'], str))
                or ('Output' in event and not isinstance(event['Output'], str))):
            self.malformed = True
            return
        super().feed(line)
        key = (event['Package'], event.get('Test'))
        if event['Action'] == 'skip' and key[1]:
            self.qualified_skips.add(key)
        if event['Action'] in ('fail', 'build-fail'):
            self.qualified_failures.add(key)
        if event['Action'] == 'output' and not key[1] and '[no test files]' in event.get('Output', ''):
            self.no_test_packages.add(key[0])
        if event.get('Package') == 'github.com/SAP/astonish/pkg/daemon' and event.get('Test') == 'TestBotEnhancedChatNoPythonDocker':
            if 'BOT_NO_PYTHON_REGRESSION:' in event.get('Output', ''):
                self.diagnosed = True
            if event.get('Action') == 'fail':
                self.finished_failure = True


def consolidation_exact_errors(evidence, package, required):
    package_id = 'github.com/SAP/astonish/' + package.removeprefix('./')
    issues = evidence.errors()
    issues += ['missing exact package/test run-pass: ' + package_id + '/' + name
               for name in required if (package_id, name) not in evidence.qualified_passes]
    issues += ['executed package/test did not finish: ' + '/'.join(key)
               for key in sorted(evidence.qualified_runs - evidence.qualified_passes)]
    if package_id not in evidence.packages_passed:
        issues.append('package did not finish with pass: ' + package_id)
    return issues


def consolidation_required_tests(tier, names):
    children = CONSOLIDATION_SUBTESTS | CONSOLIDATION_CONTROLLER_SUBTESTS.get(tier, {})
    return names + [name + '/' + child for name in names for child in children.get(name, [])]


# Approved acceptance dependencies. Exact-grant continuation of the same logical
# run is valid scheduled execution; no uninterrupted consequential run is required.
# Each dependency still requires the ENTIRE declared tier/package/subcase manifest.
CONSOLIDATION_REQUIREMENT_TIERS = {
    'three-mode-capability-parity': ('runtime-construction', 'controller-daemon', 'controller-personal-mailbox', 'runtime-captured-drill-tools', 'runtime-prepared-plan'),
    'runtime-authority-matrix': ('runtime-live-authority', 'runtime-construction', 'controller-store', 'controller-daemon', 'controller-api', 'runtime-prepared-plan'),
    'runtime-lazy-session-lifecycle': ('controller-docker-allmode', 'controller-docker-delegate', 'controller-kubernetes-home'),
    'runtime-production-wiring': ('runtime-http', 'runtime-construction', 'runtime-template-wiring', 'controller-daemon', 'controller-personal-mailbox', 'runtime-trusted-snapshot', 'runtime-prepared-plan'),
    'controller-all-mode-no-python': ('controller-docker-allmode', 'controller-docker-delegate', 'controller-kubernetes-home'),
    'controller-team-physical': ('controller-docker', 'controller-docker-allmode', 'controller-kubernetes-home'),
    'controller-cold-cross-backend': ('runtime-kubernetes-bootstrap', 'controller-store', 'storage-docker-backup-cli', 'controller-docker-allmode', 'controller-kubernetes-home'),
    'controller-authority-matrix': ('runtime-live-authority', 'runtime-construction', 'controller-store', 'controller-daemon', 'controller-api', 'runtime-prepared-plan'),
    'storage-live-kubernetes': ('controller-kubernetes-home',),
    'storage-offline-backup-restore': ('runtime-kubernetes-bootstrap', 'controller-store', 'storage-docker-backup-cli', 'controller-kubernetes-home'),
    'storage-ordinary-chat-tool-parity': ('controller-docker-allmode', 'controller-daemon', 'controller-kubernetes-home'),
    'storage-fences-and-transport-matrix': ('storage-compiled-linux', 'storage-kubernetes-adapter-fixture', 'controller-kubernetes-home'),
    'storage-cancel-stream-lifecycle': ('storage-compiled-linux', 'storage-docker', 'storage-kubernetes-adapter-fixture', 'controller-kubernetes-home'),
    'storage-durable-data-matrix': ('controller-store', 'storage-docker', 'controller-kubernetes-home'),
    'storage-complete-compiled-implementation': ('storage-docker', 'storage-docker-backup-cli', 'controller-kubernetes-home'),
    'events-full-presentation-matrix': ('events-http', 'events-projection', 'events-production-capture'),
    'events-linked-session-restore': ('events-http', 'events-projection', 'events-production-capture'),
    'clients-all-mode-conversation': ('clients-browser', 'clients-pty', 'events-http', 'events-projection'),
    'clients-shared-visual-parity': ('clients-browser', 'clients-pty', 'clients-terminal', 'events-http', 'events-projection'),
}


# Source-defined Kubernetes scenarios and public cold restore are wired below.
# Mandatory safety helpers are NONPHYSICAL; dedicated inputs and fresh live
# exact receipts remain necessary to discharge the physical scenarios.
CONSOLIDATION_REQUIREMENT_UNRESOLVED = {}
# Scenario -> (tier, actual parent). Children are taken from the exact existing
# manifests, never invented scope/mode records. Full tier completion remains
# mandatory in addition to these explicit approved-scenario associations.
CONSOLIDATION_REQUIREMENT_SCENARIOS = {
    'events-full-presentation-matrix': {
        'mixed-live-history-reconnect': ('events-http', 'TestBotPresentationMatrixHTTPAcceptance'),
        'mixed-home-live-history-reconnect': ('events-http', 'TestBotHomePresentationMatrixHTTPAcceptance'),
        'canonical-ordered-projection': ('events-projection', 'TestSessionEventProjectorOrderedParity'),
        'ordinary-adk-home-file-activity': ('events-projection', 'TestSessionEventProjectorHomeOrdinaryADKActivity'),
        'ordinary-adk-home-delegation': ('events-projection', 'TestSessionEventProjectorHomeOrdinaryADKDelegation'),
        'home-telemetry-classification': ('events-projection', 'TestBotHomeNarrativeHistoricalTelemetry'),
        'production-runtime-capture': ('events-production-capture', 'TestBotRuntimeProductionCapture'),
    },
    'events-linked-session-restore': {
        'linked-home-and-run-public-restore': ('events-http', 'TestBotLinkedSessionRestoreProjectionHTTPAcceptance'),
        'ordinary-adk-home-file-activity': ('events-projection', 'TestSessionEventProjectorHomeOrdinaryADKActivity'),
        'ordinary-adk-home-delegation': ('events-projection', 'TestSessionEventProjectorHomeOrdinaryADKDelegation'),
    },
    'clients-all-mode-conversation': {
        'title-question-typed-answer-ordered': ('clients-browser', 'TestBotChatFirstOrderedConversationBrowserAcceptance'),
        'scheduled-run-announcement-delivery': ('clients-browser', 'TestBotScheduledWorkspaceBrowserAcceptance'),
        'reviewed-preview-exact-download': ('clients-browser', 'TestBotConversationPresentationBrowserAcceptance'),
        'ordinary-source-conversation-http': ('events-http', 'TestBotChatFirstConversationHTTPAcceptance'),
        'direct-client-state-matrix': ('clients-browser', 'TestBotClientStatesSharedVisualBrowserAcceptance'),
        'mixed-built-studio': ('clients-browser', 'TestBotConversationPresentationBrowserAcceptance'),
        'mixed-native-pty': ('clients-pty', 'TestBotConversationPresentationPTYAcceptance'),
    },
    'clients-shared-visual-parity': {
        'direct-ordinary-bot-live-restore-comparison': ('clients-browser', 'TestBotClientStatesSharedVisualBrowserAcceptance'),
        'ordinary-adk-home-file-activity': ('events-projection', 'TestSessionEventProjectorHomeOrdinaryADKActivity'),
        'ordinary-adk-home-delegation': ('events-projection', 'TestSessionEventProjectorHomeOrdinaryADKDelegation'),
        'linked-ordinary-session-projection': ('events-http', 'TestBotLinkedSessionRestoreProjectionHTTPAcceptance'),
        'mixed-native-pty': ('clients-pty', 'TestBotConversationPresentationPTYAcceptance'),
        'mixed-built-studio': ('clients-browser', 'TestBotConversationPresentationBrowserAcceptance'),
        'canonical-terminal': ('clients-terminal', 'TestBotTranscriptSharedRendering'),
        'canonical-projection': ('events-projection', 'TestSessionEventProjectorOrderedParity'),
    },
    'three-mode-capability-parity': {
        'configured-three-mode-tools': ('runtime-construction', 'TestChatRuntimeCapabilityParityConfiguredServices'),
        'configured-protocols': ('runtime-construction', 'TestChatRuntimeCapabilityParityConfiguredProtocols'),
        'configured-process-file': ('runtime-construction', 'TestChatRuntimeConfiguredProcessAndFileExecution'),
        'configured-browser': ('runtime-construction', 'TestChatRuntimeBrowserArtifactModeParity'),
        'scheduled-exact-service-resume': ('controller-daemon', 'TestBotConfiguredServiceAdmissionHTTP'),
        'scheduled-exact-protocol-resume': ('controller-daemon', 'TestBotConfiguredProtocolAdmissionHTTP'),
        'personal-mailbox-persistence': ('controller-personal-mailbox', 'TestPersonalSettingsBotEmailRoundTripScopeAndClear'),
        'autonomous-plan-verifier-results': ('runtime-prepared-plan', 'TestBotPreparedPlanAnnouncementResume'),
    },
    'runtime-authority-matrix': {
        'fresh-discovery-authority': ('runtime-live-authority', 'TestLiveAuthorityBuildAndBindFreshMembership'),
        'lease-transitions': ('runtime-construction', 'TestChatRuntimePersistedLeaseTransitions'),
        'cumulative-budget': ('runtime-construction', 'TestChatRuntimeCumulativeBudgetContinuity'),
        'restricted-child': ('runtime-construction', 'TestChatRuntimeRestrictedChildAuthority'),
        'cancel-join': ('runtime-construction', 'TestChatRuntimeChildCancellationJoinedReturn'),
        'exact-owner-plan-consent': ('controller-daemon', 'TestBotOwnerPlanConsentHTTP'),
        'crash-no-replay': ('controller-daemon', 'TestBotUncertainEffectCrashHTTPNoReplay'),
        'independent-reconciliation': ('controller-store', 'TestBotApprovalCrashRecoveryEvidence'),
        'current-exact-resume': ('controller-api', 'TestBotChatExactApprovalContinuation'),
    },
    'runtime-lazy-session-lifecycle': {
        'docker-all-mode-retained': ('controller-docker-allmode', 'TestBotAllModeRetainedSessionDocker'),
        'docker-delegate-retained': ('controller-docker-delegate', 'TestBotDelegatedRetainedSessionDocker'),
        'kubernetes-all-mode-retained': ('controller-kubernetes-home', 'TestBotsLiveKubernetesAllModeRetainedLifecycle'),
        'kubernetes-delegate-retained': ('controller-kubernetes-home', 'TestBotsLiveKubernetesNoPythonScheduledContinuationDelegate'),
    },
    'runtime-production-wiring': {
        'ordinary-http-shared-runtime': ('runtime-http', 'TestStudioChatHTTPScopedRuntimeFactory'),
        'production-template-dispatch': ('runtime-template-wiring', 'TestProductionBotTemplateWiringScopedDispatch'),
        'configured-http-services': ('controller-daemon', 'TestBotConfiguredServiceAdmissionHTTP'),
        'borrowed-resource-cleanup': ('controller-daemon', 'TestProductionBotWorkerBorrowsChatResources'),
        'owner-consent-verifier-results': ('controller-daemon', 'TestBotOwnerPlanConsentHTTP'),
        'personal-mailbox-persistence': ('controller-personal-mailbox', 'TestPersonalSettingsBotEmailRoundTripScopeAndClear'),
    },
    'controller-all-mode-no-python': {
        'docker-all-mode-no-python': ('controller-docker-allmode', 'TestBotAllModeRetainedSessionDocker'),
        'docker-delegate-no-python': ('controller-docker-delegate', 'TestBotDelegatedRetainedSessionDocker'),
        'kubernetes-all-mode-no-python': ('controller-kubernetes-home', 'TestBotsLiveKubernetesAllModeRetainedLifecycle'),
        'kubernetes-delegate-no-python': ('controller-kubernetes-home', 'TestBotsLiveKubernetesNoPythonScheduledContinuationDelegate'),
    },
    'controller-team-physical': {
        'docker-team-home': ('controller-docker', 'TestBotEnhancedChatTeamNoPythonDocker'),
        'docker-team-download': ('controller-docker-allmode', 'TestBotAllModeRetainedSessionDocker'),
        'kubernetes-team-download': ('controller-kubernetes-home', 'TestBotsLiveKubernetesTeamLifecycleExactDownloads'),
    },
    'controller-cold-cross-backend': {
        'docker-cold-backup-restore': ('storage-docker-backup-cli', 'TestBotFileFirstStoppedBackupCLI'),
        'docker-cold-http': ('controller-docker-allmode', 'TestBotAllModeRetainedSessionDocker'),
        'kubernetes-cold-backup-restore': ('controller-kubernetes-home', 'TestBotsLiveKubernetesStoppedColdBrowseBackupRestore'),
    },
}
CONSOLIDATION_REQUIREMENT_SCENARIOS.update({
    'storage-offline-backup-restore': {
        'no-model-bootstrap': ('runtime-kubernetes-bootstrap', 'TestRetainedHomeNoModelPreflight'),
        'files-before-sql': ('controller-store', 'TestBackupFileFirstRestoreFilesBeforeSQL'),
        'sqlite-concurrent-restore-arbitration': ('controller-store', 'TestBackupFileFirstSQLiteConcurrentRestoreArbitration'),
        'paused-independent-ownership': ('controller-store', 'TestBackupFileFirstMappingIndependentOwnership'),
        'stopped-public-cli': ('storage-docker-backup-cli', 'TestBotFileFirstStoppedBackupCLI'),
    },
    'storage-ordinary-chat-tool-parity': {
        'all-mode-retained-shared-tools': ('controller-docker-allmode', 'TestBotAllModeRetainedSessionDocker'),
        'shared-file-worker': ('controller-daemon', 'TestBotFileFirstWorkerHTTP'),
    },
    'storage-fences-and-transport-matrix': {
        'compiled-protocol': ('storage-compiled-linux', 'TestCompiledHomeFilesProtocol'),
        'scoped-descriptor-roots': ('storage-compiled-linux', 'TestCompiledHomeFilesScopedRoots'),
        'commit-stream-fences': ('storage-compiled-linux', 'TestCompiledHomeFilesFenceAndStreamErrors'),
        'file-crash-independent-writer': ('storage-compiled-linux', 'TestCompiledHomeFilesCrashRecoveryPreservesIndependentWriter'),
        'file-special-stage-denial': ('storage-compiled-linux', 'TestCompiledHomeFilesRecoveryRejectsSpecialStages'),
        'private-recovery-before-quota': ('storage-compiled-linux', 'TestCompiledHomeFilesPrivateRecoveryBeforeQuota'),
        'workspace-crash-no-replay': ('storage-compiled-linux', 'TestCompiledWorkspaceCrashRecovery'),
        'workspace-revision-read-preservation': ('storage-compiled-linux', 'TestCompiledWorkspaceRecoveryPreservesRevisionsAndReads'),
        'workspace-special-stage-denial': ('storage-compiled-linux', 'TestCompiledWorkspaceRecoveryRejectsSpecialStages'),
        'workspace-recovery-before-quota': ('storage-compiled-linux', 'TestCompiledWorkspaceRecoveryBeforeQuota'),
        'workspace-nested-writer': ('storage-compiled-linux', 'TestCompiledWorkspaceRecoveryNestedWriter'),
        'workspace-active-writer': ('storage-compiled-linux', 'TestCompiledWorkspaceRecoveryPreservesActiveWriter'),
        'adapter-filesystem': ('storage-kubernetes-adapter-fixture', 'TestBotHomeFilesFilesystem'),
        'adapter-confinement': ('storage-kubernetes-adapter-fixture', 'TestBotHomeFilesConfinement'),
    },
    'storage-cancel-stream-lifecycle': {
        'file-residual-stage-confinement': ('storage-compiled-linux', 'TestCompiledHomeFilesResidualStages'),
        'file-cancellation-process': ('storage-compiled-linux', 'TestCompiledHomeFilesCancellationProcess'),
        'workspace-stage-cancellation': ('storage-compiled-linux', 'TestCompiledWorkspaceStageCancellationAndRead'),
        'joined-request-writer': ('storage-kubernetes-adapter-fixture', 'TestCompiledWorkspaceJoinsRequestWriter'),
        'warm-no-helper': ('storage-kubernetes-adapter-fixture', 'TestCompiledWorkspaceWarmNoHelper'),
        'docker-stream-archive': ('storage-docker', 'TestBotHomeStreamArchiveDockerLive'),
        'docker-writer-contention': ('storage-docker', 'TestBotHomeArchivePrivateWriterContentionDockerLive'),
    },
    'storage-durable-data-matrix': {
        'restore-guards': ('controller-store', 'TestBackupFileFirstRestoreGuards'),
        'sqlite-storage-lock-order': ('controller-store', 'TestBotSQLiteSQLStorageLockOrderNoSessionReentry'),
        'sqlite-concurrent-restore-arbitration': ('controller-store', 'TestBackupFileFirstSQLiteConcurrentRestoreArbitration'),
        'restored-bytes': ('controller-store', 'TestBackupFileFirstRestore'),
        'opaque-content-authority': ('controller-store', 'TestBackupFileFirstMappingRunAuthorityAndOpaqueContent'),
        'compiled-docker-no-python': ('storage-docker', 'TestCompiledHomeFilesNoPythonDocker'),
    },
    'storage-complete-compiled-implementation': {
        'compiled-docker-no-python': ('storage-docker', 'TestCompiledHomeFilesNoPythonDocker'),
        'compiled-archive': ('storage-docker', 'TestBotHomeCompiledArchiveDockerLive'),
        'cold-public-cli': ('storage-docker-backup-cli', 'TestBotFileFirstStoppedBackupCLI'),
    },
})
# Live cross-backend scenarios remain mandatory in strict mode for every storage
# matrix. The explicit local profile records each as DEFERRED/NOT PASS instead.
for key in CONSOLIDATION_REMAINING['storage']:
    if key in CONSOLIDATION_REQUIREMENT_SCENARIOS:
        CONSOLIDATION_REQUIREMENT_SCENARIOS[key]['live-retained-kubernetes'] = (
            'controller-kubernetes-home', 'TestBotsLiveKubernetesRetainedHome')
CONSOLIDATION_REQUIREMENT_SCENARIOS['controller-authority-matrix'] = dict(
    CONSOLIDATION_REQUIREMENT_SCENARIOS['runtime-authority-matrix'])


def consolidation_manifests():
    return {'runtime': CONSOLIDATION_RUNTIME, 'storage': CONSOLIDATION_STORAGE,
            'controller': CONSOLIDATION_CONTROLLER, 'events': CONSOLIDATION_EVENTS,
            'clients': CONSOLIDATION_CLIENTS}


def consolidation_requirement_evidence(phases, gates, requirements=None, defer_kubernetes_postgresql=False):
    """Account only fresh exact required tiers; never accept report labels alone.

    requirements is an internal test seam, not a CLI/imported receipt override.
    Unwired scenarios stay explicit; wired requirements are evidence-derived.
    """
    manifests = {tier: value for manifest in consolidation_manifests().values()
                 for tier, value in manifest.items()}
    if requirements is None:
        requirements = {phase: {key: {'tiers': CONSOLIDATION_REQUIREMENT_TIERS.get(key, ()),
                                      'unresolved': CONSOLIDATION_REQUIREMENT_UNRESOLVED.get(
                                          key, [] if key in CONSOLIDATION_REQUIREMENT_SCENARIOS else [reason])}
                                for key, reason in CONSOLIDATION_REMAINING[phase].items()}
                        for phase in phases}
        if defer_kubernetes_postgresql and 'storage' in requirements:
            requirements['storage']['storage-live-kubernetes']['unresolved'] = []
    results = []
    for phase in phases:
        declared = requirements.get(phase, {})
        # Omitting an ID from a map must not erase its obligation.
        for key in sorted(set(CONSOLIDATION_REMAINING.get(phase, {})) | set(declared)):
            spec = declared.get(key, {})
            errors = list(spec.get('unresolved', []))
            tiers = spec.get('tiers', ())
            if key not in CONSOLIDATION_REMAINING.get(phase, {}):
                errors.append('unknown requirement ID')
            if not tiers:
                errors.append('no complete required-tier mapping')
            dependencies = []
            tier_evidence = {}
            for tier in tiers:
                if defer_kubernetes_postgresql and tier in DEFERRED_INFRA_TIERS:
                    dependencies.append(deferred_infra_record(tier=tier))
                    continue
                matches = [gate for gate in gates if gate.get('tier') == tier]
                issues = []
                if tier not in manifests:
                    issues.append('unknown required tier')
                elif len(matches) != 1:
                    issues.append('required tier missing or duplicated')
                else:
                    package, names = manifests[tier]
                    required = consolidation_required_tests(tier, names)
                    gate = matches[0]
                    if gate.get('package') != package or gate.get('required') != required:
                        issues.append('gate does not match full declared package/subcase manifest')
                    if (gate.get('status') != 'PASS' or gate.get('fresh') is not True
                            or gate.get('prerequisites_verified') is not True or gate.get('errors')
                            or not gate.get('log') or not gate.get('command')):
                        issues.append('fresh successful gate and verified prerequisites required')
                    issues.extend('observed gate: ' + str(issue) for issue in gate.get('errors', []))
                    command = consolidation_command(tier, package, names)
                    if gate.get('command') != command or not Path(gate.get('log') or '').is_file():
                        issues.append('exact harness command and owned evidence log required')
                    else:
                        try:
                            with Path(gate['log']).open() as log:
                                evidence = ConsolidationEvidence(required, io.StringIO(), {})
                                for line in log:
                                    evidence.feed(line)
                            issues.extend(consolidation_exact_errors(evidence, package, required))
                            tier_evidence[tier] = evidence
                        except (OSError, UnicodeError):
                            issues.append('owned evidence log unreadable')
                    runner = gate.get('runner')
                    if runner is not None:
                        try:
                            if (tier not in LINUX_FIXTURE_TIERS or runner.get('kind') != 'disposable-linux-container'
                                    or not re.fullmatch(r'astonish-e2e-files-[0-9a-f]{32}', runner.get('container', ''))
                                    or not re.fullmatch(r'sha256:[0-9a-f]{64}', runner.get('image', ''))
                                    or runner.get('architecture') not in ('amd64', 'arm64')
                                    or runner.get('execution_command') != consolidation_linux_fixture_command(package, names, runner)
                                    or runner.get('create_command') != consolidation_linux_fixture_create_command(names, runner)
                                    or runner.get('copy_commands') != ([['docker', 'cp', runner['test_binary'], runner['container'] + ':/fixtures/tests']]
                                        + ([['docker', 'cp', runner['node_binary'], runner['container'] + ':/fixtures/node']] if runner.get('node_binary') else []))
                                    or runner.get('build_command') != ['go', 'test', '-c', '-p', '1', '-o', runner['test_binary'], package]
                                    or Path(runner['test_binary']).parent != Path(gate['log']).parent
                                    or hashlib.sha256(Path(runner['test_binary']).read_bytes()).hexdigest() != runner.get('test_sha256')):
                                issues.append('exact owned Linux fixture build/transport evidence required')
                            if tier == 'storage-kubernetes-adapter-fixture' and (
                                    not Path(runner.get('node_binary') or '').is_absolute()
                                    or hashlib.sha256(Path(runner['node_binary']).read_bytes()).hexdigest() != runner.get('node_sha256')):
                                issues.append('exact fresh Linux node binary evidence required')
                        except (OSError, KeyError, TypeError, ValueError):
                            issues.append('owned Linux fixture transport evidence unreadable')
                    if not set(required).issubset(gate.get('passed', [])):
                        issues.append('missing exact required subcase evidence')
                dependencies.append({'tier': tier, 'status': 'BLOCKED' if issues else 'PASS', 'errors': issues})
                errors.extend(tier + ': ' + issue for issue in issues)
            scenarios = []
            for scenario, (tier, parent) in CONSOLIDATION_REQUIREMENT_SCENARIOS.get(key, {}).items():
                if defer_kubernetes_postgresql and tier in DEFERRED_INFRA_TIERS:
                    scenarios.append(deferred_infra_record(scenario=scenario, tier=tier,
                        required=consolidation_required_tests(tier, [parent]), exact_evidence_status='NOT PASS'))
                    continue
                dependency = next((d for d in dependencies if d['tier'] == tier), None)
                package, names = manifests.get(tier, ('', []))
                required = consolidation_required_tests(tier, [parent])
                issues = []
                if parent not in names or dependency is None:
                    issues.append('approved scenario missing from full required-tier mapping: ' + tier + '/' + parent)
                elif dependency['errors']:
                    issues.extend(dependency['errors'])
                evidence = tier_evidence.get(tier)
                scenario_errors = (consolidation_exact_errors(evidence, package, required)
                                   if evidence is not None else ['exact scenario log unavailable'])
                scenarios.append({'scenario': scenario, 'tier': tier, 'required': required,
                                  'status': 'BLOCKED' if issues else 'PASS', 'errors': issues,
                                  'exact_evidence_status': 'FAIL' if scenario_errors else 'PASS',
                                  'exact_evidence_errors': scenario_errors})
                errors.extend(scenario + ': ' + issue for issue in issues)
            only_deferred = (defer_kubernetes_postgresql and key == 'storage-live-kubernetes'
                             and not errors and tiers and all(tier in DEFERRED_INFRA_TIERS for tier in tiers))
            if only_deferred:
                results.append(deferred_infra_record(phase=phase, id=key,
                    required_tiers=dependencies, scenarios=scenarios, unresolved=[]))
                continue
            results.append({'phase': phase, 'id': key, 'status': 'BLOCKED' if errors else 'PASS',
                            'acceptance_profile': 'local-deferred-kubernetes-postgresql' if defer_kubernetes_postgresql else 'strict',
                            'physical_validation': 'DEFERRED' if any(d['status'] == 'DEFERRED' for d in dependencies) else 'required',
                            'backend_scope': 'Docker-only; Kubernetes/PostgreSQL DEFERRED, NOT PASS' if defer_kubernetes_postgresql and key == 'controller-cold-cross-backend' else 'declared tiers',
                            'reason': '; '.join(errors), 'required_tiers': dependencies,
                            'scenarios': scenarios,
                            'unresolved': list(spec.get('unresolved', []))})
    return results


RETAINED_HOME_K8S_ENV = {
    'KUBECONFIG', 'ASTONISH_E2E_DEDICATED', 'ASTONISH_E2E_BACKEND',
    'ASTONISH_E2E_SANDBOX_BACKEND', 'ASTONISH_E2E_SANDBOX_NAMESPACE',
    'ASTONISH_E2E_CONTROL_PLANE_NAMESPACE', 'ASTONISH_E2E_KUBE_CONTEXT',
    'ASTONISH_E2E_RESOURCE_OWNER', 'ASTONISH_SANDBOX_IMAGE', 'ASTONISH_E2E_HOMES_PVC',
    'ASTONISH_TEST_DSN', 'ASTONISH_E2E_POSTGRES_INSTANCE',
}


def consolidation_command(tier, package, names):
    command = go_command(package, names, 'e2e' if tier in
                         ('controller-kubernetes-home', 'runtime-kubernetes-bootstrap') else None)
    if tier == 'controller-kubernetes-home':
        command[command.index('-timeout=15m')] = '-timeout=20m'
    return command


ARCHIVE_FIXTURE_PACKAGE = './pkg/store/entstore'
ARCHIVE_FIXTURE_ROOTS = ('TestBotFileInventoryScopedSQL', 'TestBotFileInventoryAllEnvelopeCategories')
ARCHIVE_FIXTURE_REQUIRED = tuple(name for root in ARCHIVE_FIXTURE_ROOTS
                                 for name in (root, root + '/personal', root + '/team'))


def archive_fixture(args):
    """Fixed Linux leaf: real temp-root service; no host recursion or ambient URL."""
    source = dict(os.environ)
    env = {k: v for k, v in file_first_env(source).items() if not k.startswith('ASTONISH_')}
    directory = Path(tempfile.mkdtemp(prefix='astonish-archive-fixture-'))
    path = args.report or directory / 'report.json'
    report = dict(schema_version=1, stage='archive-fixture', status='BLOCKED',
                  package=ARCHIVE_FIXTURE_PACKAGE, required=list(ARCHIVE_FIXTURE_REQUIRED),
                  passed=[], errors=[], fresh=False, artifact_directory=str(directory),
                  log=None, prerequisites_verified=False)
    started = time.monotonic()
    try:
        runner, issues = consolidation_linux_fixture_prerequisites(source, 'archive-fixture', env)
        report['errors'] = issues
        if issues:
            return 2
        report.update(runner=runner, prerequisites_verified=True)
        log_path = directory / 'archive-fixture.jsonl'
        report['log'] = str(log_path)
        with log_path.open('w') as log:
            evidence = ConsolidationEvidence(ARCHIVE_FIXTURE_REQUIRED, log, env)
            ok = consolidation_linux_fixture_run('archive-fixture', ARCHIVE_FIXTURE_PACKAGE,
                list(ARCHIVE_FIXTURE_ROOTS), runner, env, directory, evidence)
        issues = consolidation_exact_errors(evidence, ARCHIVE_FIXTURE_PACKAGE, ARCHIVE_FIXTURE_REQUIRED)
        if not ok:
            issues.append('test subprocess or evidence validation failed')
        package_id = 'github.com/SAP/astonish/' + ARCHIVE_FIXTURE_PACKAGE.removeprefix('./')
        report.update(status='FAIL' if issues else 'PASS', errors=issues, fresh=True,
                      passed=sorted(name for pkg, name in evidence.qualified_passes if pkg == package_id))
        return 1 if issues else 0
    except (OSError, TimeoutError, subprocess.TimeoutExpired, KeyboardInterrupt) as error:
        report.update(status='FAIL', errors=[redact(str(error), env)])
        return 1
    finally:
        report['elapsed_seconds'] = round(time.monotonic() - started, 3)
        path.write_text(json.dumps(report, indent=2) + '\n')
        print('ARCHIVE_FIXTURE_REPORT ' + str(path), flush=True)
        print('archive-fixture: ' + report['status'], flush=True)


BACKUP_FIXTURE_PACKAGE = './pkg/store/entstore'
BACKUP_FIXTURE_ROOTS = (
    'TestBotBackupSessionCollectorOwnership',
    'TestBotRestorePlatformBackupSQLiteRejectsSQLOnlyRecovery',
    'TestBotRestorePlatformBackupSQLiteRejectsMappedSQLOnlyRecovery',
    'TestBackupFileFirstRestoreFilesBeforeSQL',
)
BACKUP_FIXTURE_REQUIRED = BACKUP_FIXTURE_ROOTS + tuple(
    BACKUP_FIXTURE_ROOTS[0] + '/' + scope + suffix
    for scope in ('personal', 'team')
    for suffix in ('', '/valid', '/unknown-metadata', '/foreign-owner')
) + tuple(BACKUP_FIXTURE_ROOTS[1] + '/' + mode for mode in ('false', 'true')) + tuple(
    BACKUP_FIXTURE_ROOTS[3] + '/' + scope + suffix
    for scope in ('personal', 'team')
    for suffix in ('', '/exact', '/corrupt', '/truncated', '/trailing', '/close-error', '/interrupt-sql')
)


def backup_fixture(args):
    """Fixed Linux backup leaf with real, independently owned file services."""
    source = dict(os.environ)
    env = {k: v for k, v in file_first_env(source).items() if not k.startswith('ASTONISH_')}
    directory = Path(tempfile.mkdtemp(prefix='astonish-backup-fixture-'))
    path = args.report or directory / 'report.json'
    report = dict(schema_version=1, stage='backup-fixture', status='BLOCKED',
                  package=BACKUP_FIXTURE_PACKAGE, required=list(BACKUP_FIXTURE_REQUIRED),
                  passed=[], errors=[], fresh=False, artifact_directory=str(directory),
                  log=None, prerequisites_verified=False)
    started = time.monotonic()
    try:
        runner, issues = consolidation_linux_fixture_prerequisites(source, 'backup-fixture', env)
        report['errors'] = issues
        if issues:
            return 2
        report.update(runner=runner, prerequisites_verified=True)
        log_path = directory / 'backup-fixture.jsonl'
        report['log'] = str(log_path)
        with log_path.open('w') as log:
            evidence = ConsolidationEvidence(BACKUP_FIXTURE_REQUIRED, log, env)
            ok = consolidation_linux_fixture_run('backup-fixture', BACKUP_FIXTURE_PACKAGE,
                list(BACKUP_FIXTURE_ROOTS), runner, env, directory, evidence)
        issues = consolidation_exact_errors(evidence, BACKUP_FIXTURE_PACKAGE, BACKUP_FIXTURE_REQUIRED)
        if not ok:
            issues.append('test subprocess or evidence validation failed')
        package_id = 'github.com/SAP/astonish/' + BACKUP_FIXTURE_PACKAGE.removeprefix('./')
        report.update(status='FAIL' if issues else 'PASS', errors=issues, fresh=True,
                      passed=sorted(name for pkg, name in evidence.qualified_passes if pkg == package_id))
        return 1 if issues else 0
    except (OSError, TimeoutError, subprocess.TimeoutExpired, KeyboardInterrupt) as error:
        report.update(status='FAIL', errors=[redact(str(error), env)])
        return 1
    finally:
        report['elapsed_seconds'] = round(time.monotonic() - started, 3)
        path.write_text(json.dumps(report, indent=2) + '\n')
        print('BACKUP_FIXTURE_REPORT ' + str(path), flush=True)
        print('backup-fixture: ' + report['status'], flush=True)


SELECTION_FIXTURE_PACKAGE = './pkg/store/entstore'
SELECTION_FIXTURE_ROOTS = (
    'TestBotHomeRecoveryLegacyExistingOnly',
    'TestBotHomePersonalTeamSwitchSavedScope',
    'TestBotHomeRecoveryMalformedSelection',
    'TestBotHomeRestoredGenerationExactRecovery',
    'TestBotContentHomeConfigurationSQL',
    'TestBotContentHomeConfigurationRollback',
)
SELECTION_FIXTURE_REQUIRED = (
    SELECTION_FIXTURE_ROOTS
    + tuple('TestBotHomeRecoveryLegacyExistingOnly/' + mode for mode in ('false', 'true'))
    + tuple('TestBotHomeRecoveryMalformedSelection/' + mode for mode in (
        'malformed', 'stale-home', 'foreign-org', 'foreign-owner', 'foreign-bot',
        'foreign-team', 'foreign-ref', 'foreign-backend', 'unknown-field'))
    + tuple('TestBotContentHomeConfigurationSQL/' + scope for scope in ('personal', 'team'))
    + tuple('TestBotContentHomeConfigurationRollback/' + scope + '/' + failure
            for scope in ('personal', 'team') for failure in (
                'corrupt-copy', 'sql-after-selection', 'wrong-owner', 'wrong-home',
                'cancelled', 'missing-installer'))
)


def selection_fixture(args):
    """Fixed Linux leaf: real temp-root service; no host recursion or ambient URL."""
    source = dict(os.environ)
    env = {k: v for k, v in file_first_env(source).items() if not k.startswith('ASTONISH_')}
    directory = Path(tempfile.mkdtemp(prefix='astonish-selection-fixture-'))
    path = args.report or directory / 'report.json'
    report = dict(schema_version=1, stage='selection-fixture', status='BLOCKED',
                  package=SELECTION_FIXTURE_PACKAGE, required=list(SELECTION_FIXTURE_REQUIRED),
                  passed=[], errors=[], fresh=False, artifact_directory=str(directory),
                  log=None, prerequisites_verified=False)
    started = time.monotonic()
    try:
        runner, issues = consolidation_linux_fixture_prerequisites(source, 'selection-fixture', env)
        report['errors'] = issues
        if issues:
            return 2
        report.update(runner=runner, prerequisites_verified=True)
        log_path = directory / 'selection-fixture.jsonl'
        report['log'] = str(log_path)
        with log_path.open('w') as log:
            evidence = ConsolidationEvidence(SELECTION_FIXTURE_REQUIRED, log, env)
            ok = consolidation_linux_fixture_run('selection-fixture', SELECTION_FIXTURE_PACKAGE,
                list(SELECTION_FIXTURE_ROOTS), runner, env, directory, evidence)
        issues = consolidation_exact_errors(evidence, SELECTION_FIXTURE_PACKAGE, SELECTION_FIXTURE_REQUIRED)
        if not ok:
            issues.append('test subprocess or evidence validation failed')
        package_id = 'github.com/SAP/astonish/' + SELECTION_FIXTURE_PACKAGE.removeprefix('./')
        report.update(status='FAIL' if issues else 'PASS', errors=issues, fresh=True,
                      passed=sorted(name for pkg, name in evidence.qualified_passes if pkg == package_id))
        return 1 if issues else 0
    except (OSError, TimeoutError, subprocess.TimeoutExpired, KeyboardInterrupt) as error:
        report.update(status='FAIL', errors=[redact(str(error), env)])
        return 1
    finally:
        report['elapsed_seconds'] = round(time.monotonic() - started, 3)
        path.write_text(json.dumps(report, indent=2) + '\n')
        print('SELECTION_FIXTURE_REPORT ' + str(path), flush=True)
        print('selection-fixture: ' + report['status'], flush=True)


LINUX_FIXTURE_TIERS = frozenset({'storage-compiled-linux', 'storage-kubernetes-adapter-fixture'})


def consolidation_linux_fixture_prerequisites(source, tier, env):
    """An explicit local Linux image, never an ambient sandbox or a cluster."""
    issues = []
    if source.get('ASTONISH_TEST_DOCKER') != '1':
        issues.append('ASTONISH_TEST_DOCKER=1 required for disposable Linux fixture runner')
    image = source.get('ASTONISH_BOT_FILES_TEST_IMAGE', '')
    if not image.strip():
        issues.append('ASTONISH_BOT_FILES_TEST_IMAGE required: existing test-owned Linux image; no pull/build')
    if tier == 'storage-compiled-linux' and source.get('ASTONISH_TEST_COMPILED_HOME_FILES') != '1':
        issues.append('ASTONISH_TEST_COMPILED_HOME_FILES=1 required for opt-in root protocol fixtures')
    binary = source.get('ASTONISH_BOT_FILES_TEST_BINARY', '')
    if tier == 'storage-kubernetes-adapter-fixture':
        if (not Path(binary).is_absolute() or not Path(binary).is_file()
                or not os.access(binary, os.X_OK) or Path(binary).is_symlink()):
            issues.append('absolute executable ASTONISH_BOT_FILES_TEST_BINARY required: freshly built Linux node binary')
    for tool in ('go', 'docker'):
        if not shutil.which(tool, path=env.get('PATH', '')):
            issues.append(tool + ' required on PATH for Linux fixture runner')
    if issues:
        return None, issues
    try:
        result = subprocess.run(['docker', 'image', 'inspect', image], cwd=ROOT,
                                env=env, capture_output=True, text=True, timeout=30)
        rows = json.loads(result.stdout) if result.returncode == 0 else []
        if len(rows) != 1 or rows[0].get('Os') != 'linux' or rows[0].get('Architecture') not in ('amd64', 'arm64'):
            return None, ['existing Linux amd64/arm64 fixture image required; inspect failed (no pull)']
        image_id = rows[0].get('Id', '')
        if not re.fullmatch(r'sha256:[0-9a-f]{64}', image_id):
            return None, ['immutable local fixture image ID required']
        if tier == 'storage-kubernetes-adapter-fixture':
            with Path(binary).open('rb') as node:
                header = node.read(20)
            machine = int.from_bytes(header[18:20], 'little')
            if (header[:6] != b'\x7fELF\x02\x01'
                    or machine != {'amd64': 62, 'arm64': 183}[rows[0]['Architecture']]):
                return None, ['node binary must be a Linux ELF matching the fixture image architecture']
        return {'kind': 'disposable-linux-container', 'image': image_id,
                'architecture': rows[0]['Architecture'], 'node_binary': binary if tier == 'storage-kubernetes-adapter-fixture' else None}, []
    except (OSError, ValueError, TypeError, KeyError, subprocess.TimeoutExpired):
        return None, ['local Linux fixture image/node prerequisite probe failed']


def consolidation_linux_fixture_command(package, names, runner):
    """test2json qualifies the unmodified Go test executable with its actual package."""
    return ['go', 'tool', 'test2json', '-t', '-p',
            'github.com/SAP/astonish/' + package.removeprefix('./'),
            'docker', 'start', '--attach', runner['container']]


def consolidation_linux_fixture_create_command(names, runner):
    command = ['docker', 'create', '--pull=never', '--name', runner['container'],
               '--network=none', '--read-only', '--cap-drop=ALL', '--security-opt=no-new-privileges',
               '--pids-limit=512', '--volume', '/fixtures', '--tmpfs', '/tmp:rw,nosuid,nodev,size=1g']
    if runner.get('node_binary'):
        command += ['--env', 'ASTONISH_BOT_FILES_TEST_BINARY=/fixtures/node']
        if 'TestK8sArchiveCompiledCLI' in names:
            command += ['--env', 'ASTONISH_BOT_ARCHIVE_TEST_BINARY=/fixtures/node']
    return command + ['--env', 'ASTONISH_TEST_COMPILED_HOME_FILES=1', '--entrypoint', '/fixtures/tests',
                      runner['image'], '-test.v=test2json', '-test.timeout=15m',
                      '-test.run=^(' + '|'.join(re.escape(name) for name in names) + ')$']


def consolidation_linux_fixture_run(tier, package, names, runner, env, directory, evidence):
    # Cross-compile on the host using its resolved module/toolchain cache. No host
    # source, credentials, Docker socket or retained layers are mounted in the child.
    runner.update(container='astonish-e2e-files-' + uuid.uuid4().hex,
                  test_binary=str(directory / (tier + '.test')))
    build_env = dict(env, GOOS='linux', GOARCH=runner['architecture'], CGO_ENABLED='0')
    runner['build_command'] = ['go', 'test', '-c', '-p', '1', '-o', runner['test_binary'], package]
    with (directory / (tier + '.build.log')).open('w') as build_log:
        class BuildLog:
            def errors(self):
                return []

            def feed(self, line):
                build_log.write(redact(line, build_env))
        if not run(runner['build_command'], build_env, BuildLog()):
            return False
    runner['test_sha256'] = hashlib.sha256(Path(runner['test_binary']).read_bytes()).hexdigest()
    if runner.get('node_binary'):
        # Retain the exact bytes streamed by Docker cp alongside the receipt.
        # A source-tree build can be replaced while other gates are running;
        # hashing it now but re-reading it later is not immutable evidence.
        node_snapshot = directory / (tier + '.node')
        with node_snapshot.open('xb') as snapshot:
            snapshot.write(Path(runner['node_binary']).read_bytes())
        node_snapshot.chmod(0o555)
        runner['node_binary'] = str(node_snapshot)
        runner['node_sha256'] = hashlib.sha256(node_snapshot.read_bytes()).hexdigest()
    runner['execution_command'] = consolidation_linux_fixture_command(package, names, runner)
    runner['create_command'] = consolidation_linux_fixture_create_command(names, runner)
    runner['copy_commands'] = [['docker', 'cp', runner['test_binary'], runner['container'] + ':/fixtures/tests']]
    if runner.get('node_binary'):
        runner['copy_commands'].append(['docker', 'cp', runner['node_binary'], runner['container'] + ':/fixtures/node'])
    try:
        # Docker cp streams over the selected transport and also works when the
        # daemon cannot bind the macOS host's private /var/folders temporary path.
        for setup in [runner['create_command']] + runner['copy_commands']:
            result = subprocess.run(setup, cwd=ROOT, env=env, capture_output=True, text=True, timeout=120)
            if result.returncode:
                raise OSError('test-owned Linux fixture create/copy failed: ' + redact(result.stderr[:2000], env))
        return run(runner['execution_command'], env, evidence)
    finally:
        # A killed Docker CLI does not imply remote termination. Remove ONLY this
        # invocation's unpredictable owned name; never enumerate or sweep containers.
        result = subprocess.run(['docker', 'rm', '-f', '-v', runner['container']], cwd=ROOT, env=env,
                                capture_output=True, text=True, timeout=30)
        if result.returncode and 'No such container' not in result.stderr:
            raise OSError('test-owned Linux fixture container cleanup failed')


def consolidation_kubernetes_prerequisites(source):
    # Only explicit dedicated fixture inputs; no providers, inspector attach, PG
    # routing variables, ambient kube context, GOFLAGS, or ordinary app settings.
    env = {k: v for k, v in file_first_env(source).items()
           if not k.startswith('ASTONISH_') and not k.startswith('DOCKER_')}
    env.update({k: v for k, v in source.items() if k in RETAINED_HOME_K8S_ENV})
    issues = []
    for key, expected in (('ASTONISH_E2E_DEDICATED', '1'), ('ASTONISH_E2E_BACKEND', 'postgres'),
                          ('ASTONISH_E2E_SANDBOX_BACKEND', 'k8s')):
        if env.get(key) != expected:
            issues.append(key + '=' + expected + ' required')
    if source.get('ASTONISH_E2E_KEEP_ALIVE'):
        issues.append('ASTONISH_E2E_KEEP_ALIVE forbidden; no inspector attachment')
    dedicated = r'(astonishe2e|astonish-e2e)-[a-z0-9]([-a-z0-9]*[a-z0-9])?'
    for key in ('ASTONISH_E2E_SANDBOX_NAMESPACE', 'ASTONISH_E2E_CONTROL_PLANE_NAMESPACE',
                'ASTONISH_E2E_RESOURCE_OWNER'):
        value = env.get(key, '')
        if len(value) > 63 or not re.fullmatch(dedicated, value):
            issues.append(key + ' must name an explicit dedicated fixture')
    if env.get('ASTONISH_E2E_SANDBOX_NAMESPACE') == env.get('ASTONISH_E2E_CONTROL_PLANE_NAMESPACE'):
        issues.append('sandbox and control-plane namespaces must differ')
    config = env.get('KUBECONFIG', '')
    if (not Path(config).is_absolute() or not Path(config).is_file()
            or os.pathsep in config or str(Path(config)) != config or '..' in Path(config).parts):
        issues.append('KUBECONFIG must name one explicit absolute dedicated config file')
    if not env.get('ASTONISH_E2E_KUBE_CONTEXT', '').strip():
        issues.append('ASTONISH_E2E_KUBE_CONTEXT required; no implicit context')
    if not env.get('ASTONISH_SANDBOX_IMAGE', '').strip():
        issues.append('ASTONISH_SANDBOX_IMAGE required: test-owned source-built image; no pull/build')
    homes = env.get('ASTONISH_E2E_HOMES_PVC', '')
    if (len(homes) > 63 or not re.fullmatch(r'[a-z0-9]([-a-z0-9]*[a-z0-9])?', homes)
            or homes in ('astonish-layers', 'astonish-uppers')):
        issues.append('ASTONISH_E2E_HOMES_PVC must name an independent RWX claim')
    try:
        from urllib.parse import parse_qs
        dsn = urlsplit(env.get('ASTONISH_TEST_DSN', ''))
        query = parse_qs(dsn.query, keep_blank_values=True, strict_parsing=True)
        valid = (dsn.scheme in ('postgres', 'postgresql') and dsn.username and dsn.password
                 and dsn.hostname and dsn.port and dsn.path == '/postgres' and not dsn.fragment
                 and not any(c in dsn.hostname for c in ',/\\')
                 and query in ({'sslmode': [mode]} for mode in ('disable', 'require', 'verify-ca', 'verify-full')))
        endpoint = ('[' + dsn.hostname + ']' if ':' in (dsn.hostname or '') else dsn.hostname or '') + ':' + str(dsn.port or '')
    except ValueError:
        valid, endpoint = False, ''
    if not valid:
        issues.append('ASTONISH_TEST_DSN requires explicit PostgreSQL user/password/host/port, /postgres and sole non-fallback sslmode; no ambient routing')
    if not env.get('ASTONISH_E2E_POSTGRES_INSTANCE') or env.get('ASTONISH_E2E_POSTGRES_INSTANCE') != endpoint:
        issues.append('ASTONISH_E2E_POSTGRES_INSTANCE must match approved dedicated DSN host:port')
    for tool in ('go', 'kubectl'):
        if not shutil.which(tool, path=env.get('PATH', '')):
            issues.append(tool + ' required on PATH')
    return env, issues


def consolidation_kubernetes_probe(env):
    """Read only exact named resources. Never switch context or enumerate/sweep."""
    def capture(args):
        result = subprocess.run(['kubectl'] + args, env=env, cwd=ROOT,
                                capture_output=True, text=True, timeout=30)
        if result.returncode:
            raise OSError('dedicated Kubernetes read-only probe failed')
        return result.stdout.strip()
    context = env['ASTONISH_E2E_KUBE_CONTEXT']
    if capture(['config', 'current-context']) != context:
        return ['current-context must match ASTONISH_E2E_KUBE_CONTEXT; never switched']
    prefix = ['--context', context, '--request-timeout=15s']
    owner = env['ASTONISH_E2E_RESOURCE_OWNER']
    label = 'astonish.sap.com/e2e-owner'
    for key in ('ASTONISH_E2E_SANDBOX_NAMESPACE', 'ASTONISH_E2E_CONTROL_PLANE_NAMESPACE'):
        ns = json.loads(capture(prefix + ['get', 'namespace', env[key], '-o', 'json']))
        metadata = ns.get('metadata', {})
        if (metadata.get('name') != env[key] or metadata.get('labels', {}).get(label) != owner
                or metadata.get('deletionTimestamp')):
            return ['dedicated namespace must be positively fixture-owned and not deleting']
    volumes = set()
    for claim in ('astonish-layers', 'astonish-uppers', env['ASTONISH_E2E_HOMES_PVC']):
        pvc = json.loads(capture(prefix + ['get', 'pvc', '-n', env['ASTONISH_E2E_SANDBOX_NAMESPACE'], claim, '-o', 'json']))
        metadata, spec = pvc.get('metadata', {}), pvc.get('spec', {})
        volume = spec.get('volumeName')
        if (metadata.get('name') != claim or metadata.get('namespace') != env['ASTONISH_E2E_SANDBOX_NAMESPACE']
                or metadata.get('labels', {}).get(label) != owner or metadata.get('deletionTimestamp')
                or pvc.get('status', {}).get('phase') != 'Bound' or 'ReadWriteMany' not in spec.get('accessModes', [])
                or not volume or volume in volumes):
            return ['dedicated claims must be positively fixture-owned, independently backed, Bound RWX and not deleting']
        volumes.add(volume)
    return []


def consolidation_progress_gate(tier, package, names, source, directory, defer_kubernetes_postgresql=False):
    required = consolidation_required_tests(tier, names)
    if defer_kubernetes_postgresql and tier in DEFERRED_INFRA_TIERS:
        return deferred_infra_record(tier=tier, package=package, required=required,
            boundary=CONSOLIDATION_BOUNDARIES[tier], command=consolidation_command(tier, package, names), log=None)
    env = file_first_env(source)
    docker_tier = tier in ('storage-docker', 'storage-docker-backup-cli', 'controller-docker', 'controller-docker-allmode', 'controller-docker-delegate')
    if not docker_tier:
        env = {k: v for k, v in env.items() if not k.startswith('ASTONISH_')}
    issues = []
    if tier == 'clients-browser':
        browser = source.get('ASTONISH_BOT_BROWSER_PATH', '')
        if source.get('ASTONISH_MEMORY_BROWSER_ACCEPTANCE') != '1':
            issues.append('ASTONISH_MEMORY_BROWSER_ACCEPTANCE=1 required')
        if not Path(browser).is_absolute() or not Path(browser).is_file() or not os.access(browser, os.X_OK):
            issues.append('absolute executable ASTONISH_BOT_BROWSER_PATH required')
        env['ASTONISH_MEMORY_BROWSER_ACCEPTANCE'] = source.get('ASTONISH_MEMORY_BROWSER_ACCEPTANCE', '')
        env['ASTONISH_BOT_BROWSER_PATH'] = browser
        try:
            with (ROOT / 'web/package.json').open() as package_file:
                version = json.load(package_file)['version']
            if not isinstance(version, str) or not version or Path(version).name != version:
                raise ValueError('invalid Studio build version')
            if not (ROOT / 'web/dist' / version / 'index.html').is_file():
                issues.append('built Studio web/dist/<package version>/index.html required; build Studio explicitly first')
        except (OSError, ValueError, KeyError, TypeError):
            issues.append('readable Studio package version and built index required')
    if docker_tier:
        if env.get('ASTONISH_TEST_DOCKER') != '1':
            issues.append('ASTONISH_TEST_DOCKER=1 required; no automatic Docker execution')
        if not env.get('ASTONISH_SANDBOX_IMAGE', '').strip():
            issues.append('ASTONISH_SANDBOX_IMAGE required: explicit test-owned source-built image; no pull/build')
        layers = Path(env.get('ASTONISH_BOT_HOME_TEST_LAYERS', ''))
        if not layers.is_absolute() or not (layers / '@base/rootfs/bin/sh').is_file():
            issues.append('ASTONISH_BOT_HOME_TEST_LAYERS must be absolute existing default layers')
    linux_runner = None
    if tier in LINUX_FIXTURE_TIERS and not sys.platform.startswith('linux'):
        linux_runner, runner_issues = consolidation_linux_fixture_prerequisites(source, tier, env)
        issues.extend(runner_issues)
    if tier == 'storage-compiled-linux' and sys.platform.startswith('linux'):
        if source.get('ASTONISH_TEST_COMPILED_HOME_FILES') != '1':
            issues.append('Linux and ASTONISH_TEST_COMPILED_HOME_FILES=1 required for opt-in root protocol fixtures')
        else:
            env['ASTONISH_TEST_COMPILED_HOME_FILES'] = '1'
    if tier == 'storage-kubernetes-adapter-fixture' and sys.platform.startswith('linux'):
        binary = source.get('ASTONISH_BOT_FILES_TEST_BINARY', '')
        if (not Path(binary).is_absolute()
                or not Path(binary).is_file() or not os.access(binary, os.X_OK)):
            issues.append('Linux and absolute executable ASTONISH_BOT_FILES_TEST_BINARY required; explicit freshly built node binary, no implicit build')
        else:
            env['ASTONISH_BOT_FILES_TEST_BINARY'] = binary
    kubernetes_tier = tier == 'controller-kubernetes-home'
    if kubernetes_tier:
        env, issues = consolidation_kubernetes_prerequisites(source)
        env['ASTONISH_E2E_SANDBOX_BACKEND'] = 'k8s'
    command = consolidation_command(tier, package, names)
    log_path = directory / (tier + '.jsonl')
    gate = {'tier': tier, 'package': package, 'required': required,
            'boundary': CONSOLIDATION_BOUNDARIES[tier], 'status': 'BLOCKED',
            'passed': [], 'errors': issues, 'command': command, 'log': None,
            'evidence_scope': 'implemented subset only', 'fresh': False,
            'prerequisites_verified': not issues}
    if issues:
        return gate
    if kubernetes_tier:
        helper_package, helper_names = CONSOLIDATION_RUNTIME['runtime-kubernetes-bootstrap']
        helper = consolidation_progress_gate('runtime-kubernetes-bootstrap', helper_package,
                                              helper_names, source, directory)
        gate['bootstrap_evidence'] = helper
        if helper['status'] != 'PASS':
            gate.update(errors=['mandatory exact no-model bootstrap tests did not pass'],
                        prerequisites_verified=False)
            return gate
        try:
            issues += consolidation_kubernetes_probe(env)
        except (OSError, TimeoutError, subprocess.TimeoutExpired, ValueError, TypeError, AttributeError):
            issues.append('dedicated Kubernetes read-only ownership probe failed')
        if issues:
            gate.update(errors=issues, prerequisites_verified=False)
            return gate
    gate['log'] = str(log_path)
    started = time.monotonic()
    with log_path.open('w') as log:
        evidence = ConsolidationEvidence(required, log, env)
        try:
            if linux_runner is not None:
                gate['runner'] = linux_runner
                ok = consolidation_linux_fixture_run(tier, package, names, linux_runner, env, directory, evidence)
            else:
                ok = run(command, env, evidence)
        except (OSError, TimeoutError, subprocess.TimeoutExpired) as error:
            ok = False
            issues.append(redact(str(error), env))
    issues += consolidation_exact_errors(evidence, package, required)
    if not ok:
        issues.append('test subprocess or evidence validation failed')
    package_id = 'github.com/SAP/astonish/' + package.removeprefix('./')
    gate.update(status='FAIL' if issues else 'PASS', errors=issues, fresh=True,
                passed=sorted(name for pkg, name in evidence.qualified_passes if pkg == package_id),
                elapsed_seconds=round(time.monotonic() - started, 3))
    return gate


def consolidation_progress(args, source, directory, report):
    if args.phase == 'all':
        # Fresh original baseline plus physical regression, never historical receipts.
        consolidation_baseline(source, directory, report)
        for gate in report['gates']:
            gate['phase'] = 'baseline'
            gate['tier'] = 'baseline-' + gate['package'].rsplit('/', 1)[-1]
        regression = report['regression']
        report['gates'].append(dict(regression, phase='baseline', tier='baseline-docker-regression',
            status=('PASS' if regression['status'] == 'FIXED' else
                    'BLOCKED' if regression['status'] == 'BLOCKED' else 'FAIL')))
    phases = ('runtime', 'storage', 'controller', 'events', 'clients') if args.phase == 'all' else (args.phase,)
    report['evidence_policy'] = 'fresh exact manifest evidence; unresolved full-journey requirements block acceptance'
    manifests = consolidation_manifests()
    owners = {tier: phase for phase, manifest in manifests.items() for tier in manifest}
    scheduled = set()
    for phase in phases:
        manifest = dict(manifests[phase])
        # Execute cross-phase dependencies freshly once, rather than requiring an
        # imported receipt or duplicating their execution in --phase all.
        for key in (CONSOLIDATION_REMAINING[phase] if phase in ('clients', 'storage') else ()):
            for tier in CONSOLIDATION_REQUIREMENT_TIERS.get(key, ()):
                owner = owners.get(tier)
                if owner is not None:
                    manifest.setdefault(tier, manifests[owner][tier])
        for tier, (package, names) in manifest.items():
            if tier in scheduled:
                continue
            scheduled.add(tier)
            gate = (consolidation_progress_gate(tier, package, names, source, directory, True)
                    if getattr(args, 'defer_kubernetes_postgresql', False)
                    else consolidation_progress_gate(tier, package, names, source, directory))
            gate['phase'] = owners[tier] if args.phase == 'all' else phase
            report['gates'].append(gate)
    requirements = (consolidation_requirement_evidence(phases, report['gates'], defer_kubernetes_postgresql=True)
                    if getattr(args, 'defer_kubernetes_postgresql', False)
                    else consolidation_requirement_evidence(phases, report['gates']))
    report['requirement_evidence'] = requirements
    report['deferred_requirements'] = [item for item in requirements if item['status'] == 'DEFERRED']
    report['remaining_requirements'] = [item for item in requirements if item['status'] not in ('PASS', 'DEFERRED')]
    report['phase_acceptance'] = {}
    for phase in (CONSOLIDATION_PHASES[:-1] if args.phase == 'all' else phases):
        phase_gates = [gate for gate in report['gates'] if gate.get('phase') == phase and gate['status'] != 'DEFERRED']
        blocked = any(item['phase'] == phase for item in report['remaining_requirements'])
        report['phase_acceptance'][phase] = ('FAIL' if any(gate['status'] == 'FAIL' for gate in phase_gates)
            else 'BLOCKED' if blocked or not phase_gates or any(gate['status'] != 'PASS' for gate in phase_gates)
            else 'PASS')
    report['unverified'] += [item['id'] + ': ' + item['reason'] for item in report['remaining_requirements']]
    # Dependency PASS comes from re-reading fresh exact logs and checking the full
    # declared command/manifest/prerequisites, not merely a gate's status label.
    verified_tiers = {dependency['tier'] for item in requirements
                      for dependency in item['required_tiers'] if dependency['status'] == 'PASS'}
    verified_clients = {label for label, tier in (('built browser', 'clients-browser'),
                                                ('native PTY', 'clients-pty')) if tier in verified_tiers}
    report['unverified'] = [item for item in report['unverified'] if item not in verified_clients]
    report['status'] = ('FAIL' if any(gate['status'] == 'FAIL' for gate in report['gates'])
        else 'PASS' if report['phase_acceptance'] and all(status == 'PASS' for status in report['phase_acceptance'].values())
        else 'BLOCKED')
    return {'PASS': 0, 'FAIL': 1, 'BLOCKED': 2}[report['status']]


def consolidation_docker_regression(source, directory):
    env = file_first_env(source)
    errors = []
    if env.get('ASTONISH_TEST_DOCKER') != '1':
        errors.append('ASTONISH_TEST_DOCKER=1 required for fresh physical regression')
    if not env.get('ASTONISH_SANDBOX_IMAGE'):
        errors.append('ASTONISH_SANDBOX_IMAGE required; no automatic pull')
    layers = Path(env.get('ASTONISH_BOT_HOME_TEST_LAYERS', ''))
    if not layers.is_absolute() or not (layers / '@base/rootfs/bin/sh').is_file():
        errors.append('absolute existing default layers required')
    if errors:
        return {'status': 'BLOCKED', 'errors': errors}
    name = 'TestBotEnhancedChatNoPythonDocker'
    log_path = directory / 'docker-regression.jsonl'
    with log_path.open('w') as log:
        evidence = ConsolidationEvidence([name], log, env)
        ok = run(go_command('./pkg/daemon', [name]), env, evidence)
    skipped = any(action == 'skip' for _, action in evidence.failed)
    reproduced = not ok and evidence.diagnosed and evidence.finished_failure and not skipped
    issues = consolidation_exact_errors(evidence, './pkg/daemon', [name])
    fixed = ok and not issues
    return {'status': 'REPRODUCED' if reproduced else ('FIXED' if fixed else 'FAIL'),
            'test': name, 'log': str(log_path),
            'errors': [] if fixed else issues,
            'meaning': 'REPRODUCED is historical failure evidence only; revised acceptance requires FIXED'}


def consolidation_baseline(source, directory, report):
    """Execute the original baseline freshly; never import historical receipts."""
    http_env = {k: v for k, v in file_first_env(source).items() if not k.startswith('ASTONISH_')}
    for package, names in CONSOLIDATION_BASELINE.items():
        log_path = directory / (package.rsplit('/', 1)[-1] + '.jsonl')
        command = go_command(package, names)
        with log_path.open('w') as log:
            evidence = ConsolidationEvidence(names, log, http_env)
            ok = run(command, http_env, evidence)
        package_id = 'github.com/SAP/astonish/' + package.removeprefix('./')
        issues = consolidation_exact_errors(evidence, package, names)
        if not ok:
            issues.append('test subprocess or evidence validation failed')
        report['gates'].append({'package': package, 'required': names,
            'boundary': 'constructor' if package.endswith('launcher') else 'isolated HTTP worker',
            'status': 'PASS' if not issues else 'FAIL', 'fresh': True, 'command': command,
            'passed': sorted(name for pkg, name in evidence.qualified_passes if pkg == package_id),
            'errors': issues, 'log': str(log_path)})
    report['regression'] = consolidation_docker_regression(source, directory)
    if any(gate['status'] == 'FAIL' for gate in report['gates']) or report['regression']['status'] in ('FAIL', 'REPRODUCED'):
        report['status'] = 'FAIL'
        return 1
    if report['regression']['status'] != 'FIXED':
        report['status'] = 'BLOCKED'
        return 2
    report['status'] = 'PASS'
    return 0


def chat_consolidation(args):
    source = dict(os.environ)
    env = file_first_env(source)
    # Controlled HTTP fixtures receive neither infrastructure flags nor provider secrets.
    http_env = {k: v for k, v in env.items() if not k.startswith('ASTONISH_')}
    directory = Path(tempfile.mkdtemp(prefix='astonish-chat-consolidation-'))
    path = args.report or directory / 'report.json'
    report = {'schema_version': 1, 'stage': 'chat-consolidation', 'phase': args.phase,
              'status': 'BLOCKED', 'gates': [], 'artifact_directory': str(directory),
              'unverified': ['paid-provider workflow', 'Kubernetes', 'PostgreSQL', 'built browser', 'native PTY']}
    report['acceptance_scope'] = acceptance_scope(args)
    if getattr(args, 'defer_kubernetes_postgresql', False):
        report['deferred_validation'] = [deferred_infra_record(capability=name) for name in ('Kubernetes', 'PostgreSQL')]
    started = time.monotonic()
    try:
        if args.phase in ('runtime', 'storage', 'controller', 'events', 'clients', 'all'):
            return consolidation_progress(args, source, directory, report)
        if args.phase != 'baseline':
            report['errors'] = ['phase acceptance not implemented yet: ' + args.phase]
            return 2
        return consolidation_baseline(source, directory, report)
    except (OSError, TimeoutError, subprocess.TimeoutExpired, KeyboardInterrupt) as error:
        report.update(status='FAIL', errors=[redact(str(error), env)])
        return 1
    finally:
        report['elapsed_seconds'] = round(time.monotonic() - started, 3)
        path.write_text(json.dumps(report, indent=2) + '\n')
        print('CHAT_CONSOLIDATION_REPORT ' + str(path), flush=True)
        if getattr(args, 'defer_kubernetes_postgresql', False):
            print('Kubernetes/PostgreSQL: DEFERRED (user-requested; NOT PASS; local profile only)', flush=True)
        print('chat-consolidation/' + args.phase + ': ' + report['status'], flush=True)


def completed_source_hashes():
    """Bind receipts to current source/config bytes, including untracked tests."""
    result = subprocess.run(['git', 'ls-files', '-co', '--exclude-standard', '-z'],
                            cwd=ROOT, check=True, stdout=subprocess.PIPE)
    paths = sorted(set(result.stdout.decode().split('\0')) - {''})
    suffixes = {'.go', '.py', '.ts', '.tsx', '.js', '.jsx', '.json', '.mod', '.sum', '.yaml', '.yml', '.md', '.html', '.css'}
    return {name: hashlib.sha256((ROOT / name).read_bytes()).hexdigest() for name in paths
            if (ROOT / name).is_file() and 'web/dist/' not in name
            and (Path(name).suffix in suffixes or Path(name).name.startswith('Dockerfile'))}


def completed_storage_manifest():
    manifests = consolidation_manifests()
    result = dict(manifests['storage'])
    all_tiers = {tier: spec for manifest in manifests.values() for tier, spec in manifest.items()}
    for key in CONSOLIDATION_REMAINING['storage']:
        for tier in CONSOLIDATION_REQUIREMENT_TIERS.get(key, ()):
            if tier in all_tiers:
                result.setdefault(tier, all_tiers[tier])
    return result


def completed_filefirst_logs(report, transcript=None):
    """Old reports require the owned full stdout transcript AND zero parent exit.

    COMMAND boundaries must exactly match the current driver; labels are ignored.
    New reports use their direct owned JSONL instead.
    """
    sections = {}
    if transcript:
        command, lines, package_finished = None, [], False
        for line in Path(transcript).read_text().splitlines(keepends=True):
            if line.startswith('COMMAND '):
                if command is not None:
                    sections.setdefault(command, []).append(lines)
                command, lines, package_finished = tuple(shlex.split(line[len('COMMAND '):])), [], False
            elif command is not None:
                # Ignore only the driver's explicit wait marker. Keep every other
                # line until package completion, so malformed transport output
                # cannot disappear while extracting a Go command from stdout.
                if (line.lstrip().startswith(('{', '['))
                        or (not package_finished and not line.startswith('RUNNING (waiting for command output)'))):
                    lines.append(line)
                    try:
                        event = json.loads(line)
                        if isinstance(event, dict) and event.get('Action') == 'pass' and not event.get('Test'):
                            package_finished = True
                    except ValueError:
                        pass
        if command is not None:
            sections.setdefault(command, []).append(lines)
    logs = {}
    for gate in report['gates']:
        tier = gate['tier']
        if tier in DEFERRED_INFRA_TIERS:
            continue
        package, names = FILE_FIRST_GATES[tier]
        command = go_command(package, names)
        if gate.get('log'):
            if gate.get('command') != command:
                raise ValueError('file-first command mismatch: ' + tier)
            logs[tier] = Path(gate['log']).read_text().splitlines(keepends=True)
        else:
            matches = sections.get(tuple(command), [])
            if len(matches) != 1:
                raise ValueError('exact owned file-first transcript command missing/duplicated: ' + tier)
            logs[tier] = matches[0]
    return logs


def completed_phase6_check(storage_path, filefirst_path, transcript=None):
    storage = json.loads(Path(storage_path).read_text())
    filefirst = json.loads(Path(filefirst_path).read_text())
    for report, stage in ((storage, 'chat-consolidation'), (filefirst, 'file-first')):
        if report.get('stage') != stage or report.get('errors'):
            raise ValueError('wrong stage or report error: ' + stage)
        if report.get('acceptance_scope') != acceptance_scope(type('Args', (), {'defer_kubernetes_postgresql': True})()):
            raise ValueError('exact explicit deferred-local profile required')
    if storage.get('phase') != 'storage':
        raise ValueError('storage phase required')
    manifest = completed_storage_manifest()
    if sorted(g['tier'] for g in storage['gates']) != sorted(manifest):
        raise ValueError('full current storage manifest missing/duplicated')
    artifacts = {str(Path(storage_path).resolve()), str(Path(filefirst_path).resolve())}
    if transcript:
        artifacts.add(str(Path(transcript).resolve()))
    for gate in storage['gates']:
        tier = gate['tier']
        if tier in DEFERRED_INFRA_TIERS:
            if gate.get('status') != 'DEFERRED' or gate.get('reason') != DEFERRED_INFRA_REASON:
                raise ValueError('live tier must remain explicit NOT PASS')
            continue
        package, names = manifest[tier]
        required = consolidation_required_tests(tier, names)
        if (gate.get('package') != package or gate.get('required') != required
                or gate.get('command') != consolidation_command(tier, package, names)
                or gate.get('fresh') is not True or gate.get('prerequisites_verified') is not True
                or gate.get('errors') or not gate.get('log')):
            raise ValueError('invalid storage gate: ' + tier)
        artifacts.add(str(Path(gate['log']).resolve()))
        evidence = ConsolidationEvidence(required, io.StringIO(), {})
        for line in Path(gate['log']).read_text().splitlines(keepends=True):
            evidence.feed(line)
        issues = consolidation_exact_errors(evidence, package, required)
        if issues:
            raise ValueError(tier + ': ' + '; '.join(issues))
        runner = gate.get('runner')
        if runner:
            artifacts.update(str(Path(runner[key]).resolve()) for key in ('test_binary', 'node_binary') if runner.get(key))
    # Existing requirement validator also checks exact Linux transport/build,
    # retained binary hashes, full scenario children and prerequisite receipts.
    requirements = consolidation_requirement_evidence(('storage',), storage['gates'],
                                                       defer_kubernetes_postgresql=True)
    if not requirements or any(row['status'] not in ('PASS', 'DEFERRED') for row in requirements):
        raise ValueError('current storage requirement validation failed: ' + json.dumps(requirements))
    if sorted(g['tier'] for g in filefirst['gates']) != sorted(FILE_FIRST_GATES):
        raise ValueError('full current file-first manifest missing/duplicated')
    logs = completed_filefirst_logs(filefirst, transcript)
    for gate in filefirst['gates']:
        tier = gate['tier']
        if tier in DEFERRED_INFRA_TIERS:
            if gate.get('status') != 'DEFERRED' or gate.get('reason') != DEFERRED_INFRA_REASON:
                raise ValueError('file-first live tier must remain explicit NOT PASS')
            continue
        package, names = FILE_FIRST_GATES[tier]
        required = names + [name + '/' + scope for name in names if name in FILE_FIRST_SCOPED for scope in ('personal', 'team')]
        if gate.get('package') != package or gate.get('required') != required or gate.get('errors'):
            raise ValueError('invalid full file-first gate: ' + tier)
        if gate.get('log'):
            artifacts.add(str(Path(gate['log']).resolve()))
            if gate.get('log_sha256') != hashlib.sha256(Path(gate['log']).read_bytes()).hexdigest():
                raise ValueError('file-first JSONL hash mismatch')
        evidence = ConsolidationEvidence(required, io.StringIO(), {})
        for line in logs[tier]:
            evidence.feed(line)
        issues = consolidation_exact_errors(evidence, package, required)
        if issues:
            raise ValueError(tier + ': ' + '; '.join(issues))
    return {path: hashlib.sha256(Path(path).read_bytes()).hexdigest() for path in sorted(artifacts)}


def completed_final_quality_commands():
    packages = ['./pkg/chatruntime/...', './pkg/launcher/...', './pkg/api/...', './pkg/bot/...',
                './pkg/sandbox/...', './pkg/store/...', './pkg/tui/...', './pkg/client/...',
                './pkg/daemon/...', './pkg/tools/...', './pkg/browser/...', './cmd/astonish/...']
    return {
        'python': ['python3', '-B', '-m', 'unittest', 'discover', '-s', 'tests/e2eboot', '-p', '*acceptance*test.py'],
        'typecheck': ['npm', '--prefix', 'web', 'run', 'typecheck'],
        'build': ['npm', '--prefix', 'web', 'run', 'build'],
        'frontend': ['npm', '--prefix', 'web', 'test'],
        'go': ['go', 'test', '-json', '-p', '2', '-timeout=15m'] + packages,
        'lint': ['golangci-lint', 'run'] + packages,
        'diff': ['git', 'diff', '--check'],
    }


def completed_exact_log(path, package, required):
    evidence = ConsolidationEvidence(required, io.StringIO(), {})
    with Path(path).open() as log:
        for line in log:
            evidence.feed(line)
    issues = consolidation_exact_errors(evidence, package, required)
    if issues:
        raise ValueError(str(path) + ': ' + '; '.join(issues))
    return evidence


def completed_final_check(baseline_path, all_path, quality_path, coverage_reports=()):
    """Recheck actual complete runs; labels alone never discharge a gate."""
    artifacts = {str(Path(path).resolve()) for path in (baseline_path, all_path, quality_path)}
    scope = acceptance_scope(type('Args', (), {'defer_kubernetes_postgresql': True})())
    def regression(gate):
        if gate.get('test') != 'TestBotEnhancedChatNoPythonDocker' or gate.get('errors') or not gate.get('log'):
            raise ValueError('exact physical baseline regression missing')
        completed_exact_log(gate['log'], './pkg/daemon', [gate['test']])
        artifacts.add(str(Path(gate['log']).resolve()))
    def baseline_gate(gate, package, names):
        if (gate.get('package') != package or gate.get('required') != names
                or gate.get('command') != go_command(package, names) or gate.get('fresh') is not True
                or gate.get('errors') or not gate.get('log')):
            raise ValueError('exact current baseline gate required')
        completed_exact_log(gate['log'], package, names)
        artifacts.add(str(Path(gate['log']).resolve()))
    baseline = json.loads(Path(baseline_path).read_text())
    full = json.loads(Path(all_path).read_text())
    for report, phase in ((baseline, 'baseline'), (full, 'all')):
        if (report.get('stage') != 'chat-consolidation' or report.get('phase') != phase
                or report.get('acceptance_scope') != scope or report.get('errors')):
            raise ValueError('exact current ' + phase + ' report/profile required')
    if sorted(g.get('package', '') for g in baseline['gates']) != sorted(CONSOLIDATION_BASELINE):
        raise ValueError('full baseline manifest missing/duplicated')
    for gate in baseline['gates']:
        baseline_gate(gate, gate['package'], CONSOLIDATION_BASELINE[gate['package']])
    regression(baseline['regression'])
    manifests = consolidation_manifests()
    manifest = {tier: spec for entries in manifests.values() for tier, spec in entries.items()}
    baseline_tiers = {'baseline-' + package.rsplit('/', 1)[-1]: (package, names)
                      for package, names in CONSOLIDATION_BASELINE.items()}
    expected = set(manifest) | set(baseline_tiers) | {'baseline-docker-regression'}
    if sorted(g['tier'] for g in full['gates']) != sorted(expected):
        raise ValueError('full current all manifest missing/duplicated')
    for gate in full['gates']:
        tier = gate['tier']
        if tier in baseline_tiers:
            baseline_gate(gate, *baseline_tiers[tier])
            continue
        if tier == 'baseline-docker-regression':
            regression(gate)
            continue
        if tier in DEFERRED_INFRA_TIERS:
            if gate.get('status') != 'DEFERRED' or gate.get('reason') != DEFERRED_INFRA_REASON:
                raise ValueError('live tier must remain explicit DEFERRED NOT PASS')
            continue
        package, names = manifest[tier]
        required = consolidation_required_tests(tier, names)
        if (gate.get('package') != package or gate.get('required') != required
                or gate.get('command') != consolidation_command(tier, package, names)
                or gate.get('fresh') is not True or gate.get('prerequisites_verified') is not True
                or gate.get('errors') or not gate.get('log')):
            raise ValueError('invalid full all gate: ' + tier)
        completed_exact_log(gate['log'], package, required)
        artifacts.add(str(Path(gate['log']).resolve()))
        runner = gate.get('runner')
        if runner:
            artifacts.update(str(Path(runner[key]).resolve()) for key in ('test_binary', 'node_binary') if runner.get(key))
    phases = ('runtime', 'storage', 'controller', 'events', 'clients')
    requirements = consolidation_requirement_evidence(phases, full['gates'], defer_kubernetes_postgresql=True)
    if (not requirements or any(row['status'] not in ('PASS', 'DEFERRED') for row in requirements)
            or full.get('requirement_evidence') != requirements or full.get('remaining_requirements') != []):
        raise ValueError('current complete all requirement/scenario validation failed')
    artifacts.update(completed_quality_check(quality_path, (all_path,) + tuple(coverage_reports)))
    return {path: hashlib.sha256(Path(path).read_bytes()).hexdigest() for path in sorted(artifacts)}


# Exact optional diagnostics outside this consolidation's controlled fixtures.
# Never infer exemptions from a package, a name prefix, or a skip message.
QUALITY_OPTIONAL_DIAGNOSTICS = {
    ('github.com/SAP/astonish/pkg/api', name): reason
    for reason, names in (
        ('paid-provider replay prohibited by user', (
            'TestBotCapturedConfiguredReviewerLive', 'TestBotRealProgressBrowserAcceptance',
            'TestBotRealSidecarBrowserAcceptance', 'TestBotRealStockHTTPAcceptance',
            'TestBotRealStockTitleLegacyLiveHTTPDiagnostic', 'TestBotRealStockTitleLiveHTTPDiagnostic',
            'TestBotWorkCitationModelOnlyReproduction', 'TestBotWorkFormatRecoveryLive',
            'TestBotWorkHomeModelOnlyReproduction', 'TestBotWorkModelOnlyReproduction',
            'TestDiagnosticRealStockReview')),
        ('private historical capture diagnostic; controlled capturedProxy/exactworkflow remain mandatory', (
            'TestBotCapturedArtifactReviewCoverage', 'TestBotCapturedCompletionEligibility',
            'TestBotCapturedCompletionReviewEntry', 'TestBotContentCitationDiagnosticRecordedFailure',
            'TestBotRealProgressBrowserEvidence', 'TestBotRealProgressBrowserPreflight',
            'TestBotRealProgressCapturedExecution', 'TestBotRealSidecarBrowserPreflight',
            'TestBotRealSidecarCapturedAssessment', 'TestBotRealStockTitleLiveHTTPEvidence',
            'TestLiveProgressInspectRetainedBrowser')),
    ) for name in names
}
QUALITY_OPTIONAL_DIAGNOSTICS.update({
    ('github.com/SAP/astonish/pkg/api', 'TestBotGenerationHealthHTTP130Seconds'):
        'optional 130-second diagnostic; canonical bounded generation/interruption/reconnect gates remain mandatory',
    ('github.com/SAP/astonish/pkg/daemon', 'TestBotExactRealProviderDockerReproduction'):
        'paid real-provider replay prohibited; controlled exactworkflow is mandatory',
    ('github.com/SAP/astonish/pkg/daemon', 'TestBotGenuineCorrectedDockerPublication'):
        'paid reviewer prohibited; controlled publication/exact bytes are mandatory',
    ('github.com/SAP/astonish/pkg/daemon', 'TestBotInitialAnswerDockerContinuationReproduction'):
        'private real-provider diagnostic; controlled startup/continuation remain mandatory',
    ('github.com/SAP/astonish/pkg/daemon', 'TestBotCapturedCompletionDockerRecovery'):
        'private historical captured event diagnostic; controlled capturedProxy remains mandatory',
    ('github.com/SAP/astonish/pkg/launcher', 'TestResumeSession_RealPoisonedSession'):
        'unavailable private historical Code session diagnostic; ordinary Code tests remain mandatory',
    ('github.com/SAP/astonish/pkg/sandbox/docker', 'TestProductionBotIODiagnostic'):
        'optional private production IO diagnostic; owned persistence/performance gates remain mandatory',
    ('github.com/SAP/astonish/pkg/browser', 'TestResolveCDPURL_DirectFallback'):
        'unchanged diagnostic intentionally times out against random non-9222 test port; not live browser evidence',
    ('github.com/SAP/astonish/pkg/tools', 'TestRunFlow_ExecutionError'):
        'unchanged unconditional placeholder diagnostic; configured actual flow execution gate remains mandatory',
})
# Packages without source tests are structural, not skipped-test acceptance.
QUALITY_NO_TEST_PACKAGES = frozenset({
    'github.com/SAP/astonish/pkg/sandbox/openshell/gen/openshellv1',
    'github.com/SAP/astonish/pkg/sandbox/tmplmeta',
    'github.com/SAP/astonish/pkg/store/pgutil',
    'github.com/SAP/astonish/pkg/tui/backend',
})


def completed_quality_skip_errors(evidence, coverage):
    """Reconcile exact supplemental RUN/PASS; never mutate/promote broad results."""
    if evidence.malformed or evidence.qualified_failures or not evidence.qualified_runs:
        raise ValueError('broad Go quality malformed/failed/empty')
    if not {pkg for pkg, _ in evidence.qualified_runs}.issubset(evidence.packages_passed):
        raise ValueError('broad Go quality package termination missing')
    package_skips = {name for name, action in evidence.failed if action == 'skip'} - {
        name for _, name in evidence.qualified_skips}
    if not package_skips.issubset(evidence.no_test_packages & QUALITY_NO_TEST_PACKAGES):
        raise ValueError('unknown skipped package: ' + repr(sorted(package_skips)))
    incomplete = evidence.qualified_runs - evidence.qualified_passes - evidence.qualified_skips
    missing = incomplete | {key for key in evidence.qualified_skips
                            if key not in coverage and key not in QUALITY_OPTIONAL_DIAGNOSTICS}
    if missing:
        raise ValueError('broad Go quality raw JSONL exact mandatory skip coverage missing: ' + '; '.join(
            pkg + '::' + name for pkg, name in sorted(missing)))
    return {pkg + '::' + name: ('exact supplemental RUN/PASS: ' + coverage[(pkg, name)]
            if (pkg, name) in coverage else 'NOT PASS: ' + QUALITY_OPTIONAL_DIAGNOSTICS[(pkg, name)])
            for pkg, name in sorted(evidence.qualified_skips)}


def completed_quality_coverage(reports, artifacts):
    """Only fresh exact command/raw-log gates may discharge broad skips."""
    coverage = {}
    manifests = {tier: spec for entries in consolidation_manifests().values() for tier, spec in entries.items()}
    scopes = dict(FILE_FIRST_GATES)
    scopes.update(manifests)
    scopes.update({'baseline-' + p.rsplit('/', 1)[-1]: (p, names) for p, names in CONSOLIDATION_BASELINE.items()})
    for report_path in reports:
        report = json.loads(Path(report_path).read_text())
        artifacts.add(str(Path(report_path).resolve()))
        gates = list(report.get('gates', []))
        if report.get('stage') == 'chat-consolidation' and report.get('phase') == 'baseline':
            gates = [dict(g, tier='baseline-' + g['package'].rsplit('/', 1)[-1]) for g in gates]
            if report.get('regression'):
                gates.append(dict(report['regression'], tier='baseline-docker-regression'))
        for gate in gates:
            if gate.get('status') == 'DEFERRED':
                if gate.get('tier') not in DEFERRED_INFRA_TIERS or gate.get('reason') != DEFERRED_INFRA_REASON:
                    raise ValueError('unknown deferred supplemental tier')
                continue
            # The physical baseline regression uses its own proven exact log.
            if gate.get('tier') == 'baseline-docker-regression':
                package, required = './pkg/daemon', [gate['test']]
                if gate.get('test') != 'TestBotEnhancedChatNoPythonDocker' or gate.get('errors'):
                    raise ValueError('failed/unknown supplemental baseline regression')
            else:
                package, required = gate.get('package'), gate.get('required')
                parents = list(dict.fromkeys(n.split('/')[0] for n in (required or [])))
                expected = (consolidation_command(gate['tier'], package, parents)
                            if gate.get('tier') in {tier for entries in consolidation_manifests().values() for tier in entries}
                            else go_command(package, parents))
                if gate.get('tier') in scopes:
                    scoped_package, scoped_names = scopes[gate['tier']]
                    if package != scoped_package or set(parents) != set(scoped_names):
                        raise ValueError('supplemental tier package/test scope mismatch')
                elif (report.get('schema_version') != 'skip-coverage-v1'
                        or not set(parents).issubset(QUALITY_LOCAL_EXTRA_TESTS.get(package, ()))):
                    raise ValueError('unknown supplemental scope/test')
                if (gate.get('status') != 'PASS' or gate.get('fresh') is not True
                        or gate.get('errors') or not required or gate.get('command') != expected):
                    raise ValueError('fresh exact supplemental command required: ' + str(gate.get('tier')))
            runner = gate.get('runner')
            if report.get('schema_version') == 'skip-coverage-v1':
                if gate.get('prerequisites_verified') is not True:
                    raise ValueError('extra prerequisites must be verified')
                if package == './pkg/sandbox/k8s' and set(required) != {'TestBotHomePurgeFilesystem'} and not runner:
                    raise ValueError('local Kubernetes filesystem fixtures require owned Linux runner')
            if gate.get('log_sha256') and hashlib.sha256(Path(gate['log']).read_bytes()).hexdigest() != gate['log_sha256']:
                raise ValueError('supplemental raw log digest mismatch')
            if runner:
                if (runner.get('kind') != 'disposable-linux-container'
                        or not re.fullmatch(r'astonish-e2e-files-[0-9a-f]{32}', runner.get('container', ''))
                        or not re.fullmatch(r'sha256:[0-9a-f]{64}', runner.get('image', ''))
                        or runner.get('architecture') not in ('amd64', 'arm64')
                        or runner.get('execution_command') != consolidation_linux_fixture_command(package, parents, runner)
                        or runner.get('create_command') != consolidation_linux_fixture_create_command(parents, runner)
                        or runner.get('build_command') != ['go', 'test', '-c', '-p', '1', '-o', runner['test_binary'], package]
                        or hashlib.sha256(Path(runner['test_binary']).read_bytes()).hexdigest() != runner.get('test_sha256')
                        or (runner.get('node_binary') and hashlib.sha256(Path(runner['node_binary']).read_bytes()).hexdigest() != runner.get('node_sha256'))):
                    raise ValueError('exact immutable owned Linux supplemental transport required')
                artifacts.update(str(Path(runner[k]).resolve()) for k in ('test_binary', 'node_binary') if runner.get(k))
            evidence = completed_exact_log(gate['log'], package, required)
            artifacts.add(str(Path(gate['log']).resolve()))
            coverage.update({key: str(Path(gate['log']).resolve()) for key in evidence.qualified_passes})
    return coverage


def completed_skip_inventory(quality_path, reports):
    artifacts = set()
    coverage = completed_quality_coverage(reports, artifacts)
    quality = json.loads(Path(quality_path).read_text())
    if quality.get('schema_version') == 'quality-delta-v1':
        quality = json.loads(Path(quality['base_quality']).read_text())
    gate = next(g for g in quality['gates'] if g['id'] == 'go')
    if gate.get('exit_code') != 0 or gate.get('log_sha256') != hashlib.sha256(Path(gate['log']).read_bytes()).hexdigest():
        raise ValueError('successful immutable broad quality log required')
    evidence = ConsolidationEvidence([], io.StringIO(), {})
    for line in Path(gate['log']).read_text().splitlines():
        evidence.feed(line + '\n')
    if evidence.malformed or evidence.qualified_failures:
        raise ValueError('failed/malformed broad quality cannot be reconciled')
    missing = evidence.qualified_skips - set(coverage) - set(QUALITY_OPTIONAL_DIAGNOSTICS)
    return evidence, coverage, sorted(missing)


# Exact executable extra-fixture allowlist; unknown skips block, never execute
# an arbitrary newly added/private test just because it occurred in broad quality.
QUALITY_LOCAL_EXTRA_TESTS = {
    './pkg/api': frozenset('''TestBostonQuestionCleanBrowserAcceptance
TestBotAgentWorkBrowserAcceptance TestBotAmbiguousTitleQuestionBrowserAcceptance
TestBotBlockedExplanationBrowserAcceptance TestBotBudgetStopBrowserAcceptance
TestBotChatFirstWorkspaceBrowserAcceptance TestBotCheckpointFailureBrowserAcceptance
TestBotComposerRevisionBrowserAcceptance TestBotDetailsWithoutSkillsBrowserAcceptance
TestBotEmployeeBrowserAcceptance TestBotEmployeeEscalationBrowserAcceptance
TestBotGenerationHealthBrowser TestBotGenericRuntimeFailureBrowserAcceptance
TestBotPermanentDeleteBrowserAcceptance TestBotProgressBrowserAcceptance
TestBotResponsibilityConfirmedOnlyBrowserAcceptance TestBotScheduleConfirmedOnlyBrowserAcceptance
TestBotScheduledNewRunProcessDockerAcceptance TestBotSkillsBrowserAcceptance
TestBotTaskWorkspaceHTTPAcceptance TestBotThinkingRestoreBrowserAcceptance
TestBotTitleChatBrowserAcceptance TestBotTitleConfirmationDockerBrowserAcceptance
TestBotTitleTeamCustomBrowserAcceptance TestBotTitleTeamOptionBrowserAcceptance
TestBotWorkQualityBrowserAcceptance TestBotWorkspaceBrowserAcceptance
TestChatChronologyHTTPAcceptance_ActionableBoundary TestChatChronologyHTTPAcceptance_Baseline
TestChatChronologyHTTPAcceptance_Browser TestChatChronologyHTTPAcceptance_EdgeCases
TestChatDelegationRegressionBrowser TestChatGenerationProgressBrowser
TestDelegationHandoffBrowserAcceptance TestFileToolAPILiveDeliveryRestore
TestLiveProgressBrowserTimeoutTransition TestLiveProgressRenderedMermaidComparison
TestMemoryHTTPAcceptance_Browser TestPlanRevisionBrowserAcceptance'''.split()),
    './pkg/browser': frozenset({'TestLocalBrowserReuseAcceptance'}),
    './pkg/daemon': frozenset({'TestBotKnowledgeDockerEveryTurn',
        'TestBotPermanentDeleteAttachedDockerAcceptance', 'TestBotTaskScheduleHTTPAcceptance'}),
    './pkg/launcher': frozenset({'TestBotConfiguredSearchPhysicalMCP',
        'TestBotTaskWorkspaceArchiveDocker', 'TestBotTaskWorkspaceDockerIntegration', 'TestCodeBrowserLoopbackAcceptance'}),
    './pkg/sandbox/docker': frozenset('''TestBotHomeAdmissionDockerLive TestBotHomeFilesDockerLive
TestBotHomeFilesMissingDockerLive TestBotHomeHelperInspectionDockerLive TestBotHomeWorkspace
TestBotHomeWorkspaceScratchPinnedInput TestBotKnowledgeDockerPhysical TestBotSessionFilesDockerLive
TestCompiledHomeFilesStaleAttachmentDockerLive TestCompiledKnowledgeNodeDockerNoPython
TestCompiledScriptNodeDockerNoPython TestCompiledWorkspaceNodeDocker
TestCompiledWorkspaceNodeDockerNestedCommitReads TestDetachedCompiledHomeFilesDockerLive
TestDockerPersistenceAcceptance TestHealth_LiveDocker TestHomeFileTransactionHelperDockerLive'''.split()),
    './pkg/sandbox/k8s': frozenset('''TestBotHomeContentReadbackAdapter TestBotHomeFilesCancelBlockedUpload
TestBotHomeFilesMissingAndUnsafe TestBotHomeFilesPrivateProspectiveQuota TestBotHomeFilesPrivateSharedLock
TestBotHomeFilesRejectForgedContentMetadata TestBotHomeFilesRootIdentity TestBotHomeOfflineReadFilesystem
TestBotKnowledgeCompiledFilesystem TestK8sArchiveCompiledCLI TestBotHomePurgeFilesystem'''.split()),
}


def completed_collect_skip_coverage(quality_path, reports, output_path, selected=None):
    """Bounded owned extra gates only; no providers, daemon or existing Bot replay."""
    evidence, coverage, missing = completed_skip_inventory(quality_path, reports)
    grouped = {}
    for package, name in missing:
        parent = name.split('/')[0]
        identifier = package.removeprefix('github.com/SAP/astonish/').replace('/', '-')
        if package.endswith('/k8s'):
            identifier += '-purge' if parent == 'TestBotHomePurgeFilesystem' else '-linux'
        grouped.setdefault(identifier, ( './' + package.removeprefix('github.com/SAP/astonish/'), set()))[1].add(parent)
    print('MISSING_EXACT_COVERAGE', json.dumps([p + '::' + n for p, n in missing]), flush=True)
    print('EXTRA_GATES', json.dumps({key: go_command(package, sorted(names)) for key, (package, names) in grouped.items()}), flush=True)
    if selected is None:
        return
    if selected not in grouped:
        raise ValueError('unknown or already covered extra gate: ' + selected)
    output_path = Path(output_path).resolve()
    if output_path.exists():
        raise ValueError('extra output must be new')
    directory = Path(tempfile.mkdtemp(prefix='astonish-skip-coverage-'))
    package, parents = grouped[selected]
    parents = sorted(parents)
    if not set(parents).issubset(QUALITY_LOCAL_EXTRA_TESTS.get(package, ())):
        raise ValueError('unknown extra tests require explicit scope review, never automatic execution')
    required = sorted({n for pkg, n in missing if './' + pkg.removeprefix('github.com/SAP/astonish/') == package
                       and n.split('/')[0] in parents} | set(parents))
    source = dict(os.environ)
    env = file_first_env(source)
    # No ambient paid/provider routing. The explicit local gates use controlled fixtures.
    env = {k: v for k, v in env.items() if not k.startswith('ASTONISH_')}
    env.update({k: source[k] for k in ('ASTONISH_TEST_DOCKER', 'ASTONISH_SANDBOX_IMAGE',
        'ASTONISH_BOT_HOME_TEST_LAYERS', 'ASTONISH_BOT_HOME_TEST_TEMPLATE',
        'ASTONISH_BOT_FILES_TEST_BINARY', 'ASTONISH_TEST_COMPILED_HOME_FILES',
        'ASTONISH_TEST_TASK_CONTINUITY', 'ASTONISH_BOT_BROWSER_PATH') if k in source})
    env['ASTONISH_TEST_TASK_WORKSPACE'] = '1'
    env['ASTONISH_TEST_TASK_EXECUTION'] = '1'
    env['ASTONISH_TEST_CONFIGURED_SEARCH'] = '1'
    env['ASTONISH_TEST_SEARCH_NODE'] = source.get('ASTONISH_BOT_FILES_TEST_BINARY', '')
    env['ASTONISH_CODE_BROWSER_PATH'] = source.get('ASTONISH_BOT_BROWSER_PATH', '')
    env['ASTONISH_TEST_WORKSPACE_BINARY'] = source.get('ASTONISH_BOT_FILES_TEST_BINARY', '')
    env['ASTONISH_BOT_ARCHIVE_TEST_BINARY'] = source.get('ASTONISH_BOT_FILES_TEST_BINARY', '')
    for key in ('ASTONISH_MEMORY_BROWSER_ACCEPTANCE', 'ASTONISH_STREAM_BROWSER_ACCEPTANCE',
                'ASTONISH_BOT_DELETE_BROWSER_ACCEPTANCE', 'ASTONISH_LOCAL_BROWSER_ACCEPTANCE',
                'ASTONISH_CODE_BROWSER_ACCEPTANCE', 'ASTONISH_FILE_TOOL_API_LIVE',
                'ASTONISH_BOT_BROWSER_ACCEPTANCE', 'ASTONISH_BROWSER_CONTEXT_TEST'):
        env[key] = '1'
    if source.get('ASTONISH_TEST_DOCKER') != '1' or not source.get('ASTONISH_SANDBOX_IMAGE'):
        raise ValueError('explicit owned Docker/image inputs required')
    browser = Path(source.get('ASTONISH_BOT_BROWSER_PATH', ''))
    if not browser.is_absolute() or not browser.is_file() or not os.access(browser, os.X_OK):
        raise ValueError('explicit local browser executable required')
    command = go_command(package, parents)
    runner = None
    if selected.endswith('-linux'):
        runner, errors = consolidation_linux_fixture_prerequisites(source, 'storage-kubernetes-adapter-fixture', env)
        if errors:
            raise ValueError('; '.join(errors))
    if selected.endswith('-purge'):
        # Test-owned empty disposable containers only, no retained or host mounts.
        env['ASTONISH_BOT_HOME_PURGE_TEST_IMAGE'] = source['ASTONISH_SANDBOX_IMAGE']
        env['ASTONISH_BOT_HOME_PURGE_MOUNT_TEST'] = '1'
    log_path = directory / (selected + '.jsonl')
    gate = dict(tier=selected, package=package, required=required, command=command,
                fresh=True, prerequisites_verified=True, log=str(log_path), errors=[], status='FAIL')
    with log_path.open('w') as log:
        observed = ConsolidationEvidence(required, log, env)
        if runner:
            gate['runner'] = runner
            ok = consolidation_linux_fixture_run('storage-kubernetes-adapter-fixture', package, parents,
                                                 runner, env, directory, observed)
        else:
            ok = run(command, env, observed)
    gate['errors'] = consolidation_exact_errors(observed, package, required)
    gate['passed'] = sorted(n for pkg, n in observed.qualified_passes)
    gate['status'] = 'PASS' if ok and not gate['errors'] else 'FAIL'
    output_path.write_text(json.dumps(dict(schema_version='skip-coverage-v1', gates=[gate]), indent=2) + '\n')
    if gate['status'] != 'PASS':
        raise ValueError('extra gate did not pass (including every leaf): ' + str(output_path))


def completed_quality_base_check(quality, artifacts, coverage=None):
    commands = completed_final_quality_commands()
    for path in (ROOT / 'web/dist').rglob('*'):
        if path.is_file():
            artifacts.add(str(path.resolve()))
    if sorted(g['id'] for g in quality['gates']) != sorted(commands):
        raise ValueError('full quality manifest missing/duplicated')
    for gate in quality['gates']:
        if (gate.get('command') != commands[gate['id']] or gate.get('exit_code') != 0
                or gate.get('cwd') != str(ROOT) or not gate.get('log')
                or gate.get('log_sha256') != hashlib.sha256(Path(gate['log']).read_bytes()).hexdigest()):
            raise ValueError('actual exact successful quality command/hash required: ' + gate['id'])
        artifacts.add(str(Path(gate['log']).resolve()))
        if gate['id'] == 'go':
            evidence = ConsolidationEvidence([], io.StringIO(), {})
            with Path(gate['log']).open() as log:
                for line in log:
                    evidence.feed(line)
            completed_quality_skip_errors(evidence, coverage or {})


# Narrow reconciliation policy, not a snapshot exclusion. These files still
# participate in every hash; additions/deletions and all other drift are blocked.
QUALITY_DELTA_FILES = {
    'cmd/astonish/code_theme_catalog_pty_test.go',
    'docs/architecture/terminal-app.md',
    'tests/e2eboot/bots_acceptance_driver.py',
    'tests/e2eboot/bots_acceptance_driver_test.py',
}


def completed_quality_delta_changes(before, after):
    changed = sorted(name for name in set(before) | set(after) if before.get(name) != after.get(name))
    if (not changed or not set(changed).issubset(QUALITY_DELTA_FILES)
            or any(name not in before or name not in after for name in changed)):
        raise ValueError('quality snapshot delta contains unknown source/addition/deletion or is empty: ' + repr(changed))
    return [dict(path=name, before=before[name], after=after[name]) for name in changed]


def completed_quality_delta_commands(changes):
    paths = {row['path'] for row in changes}
    commands = {}
    if 'cmd/astonish/code_theme_catalog_pty_test.go' in paths:
        commands['go-cmd'] = ['go', 'test', '-json', '-count=1', '-p', '2', '-timeout=15m', './cmd/astonish/...']
        commands['lint-cmd'] = ['golangci-lint', 'run', './cmd/astonish/...']
    if any(path.startswith('tests/e2eboot/') for path in paths):
        commands['python'] = completed_final_quality_commands()['python']
    # Markdown has no executable consumers; whitespace validation is its only
    # applicable original gate. All executable changes have their full replay.
    commands['diff'] = completed_final_quality_commands()['diff']
    return commands


def completed_quality_go_evidence(path):
    evidence = ConsolidationEvidence([], io.StringIO(), {})
    with Path(path).open() as log:
        for line in log:
            evidence.feed(line)
    if (evidence.errors() or not evidence.qualified_runs
            or evidence.qualified_runs != evidence.qualified_passes
            or not {pkg for pkg, _ in evidence.qualified_runs}.issubset(evidence.packages_passed)):
        raise ValueError('full affected package replay incomplete/failed/skipped')
    return evidence


def completed_quality_check(quality_path, coverage_reports=()):
    quality_path = Path(quality_path).resolve()
    quality = json.loads(quality_path.read_text())
    artifacts = {str(quality_path)}
    current = completed_source_hashes()
    coverage = completed_quality_coverage(coverage_reports, artifacts)
    if quality.get('schema_version') != 'quality-delta-v1':
        if quality.get('source_hashes') != current:
            raise ValueError('quality source snapshot missing/stale')
        completed_quality_base_check(quality, artifacts, coverage)
    else:
        base_path = Path(quality['base_quality']).resolve()
        if quality.get('base_sha256') != hashlib.sha256(base_path.read_bytes()).hexdigest():
            raise ValueError('original quality receipt digest mismatch')
        base = json.loads(base_path.read_text())
        if base.get('schema_version') == 'quality-delta-v1':
            raise ValueError('nested quality delta forbidden')
        completed_quality_base_check(base, artifacts, coverage)
        artifacts.add(str(base_path))
        if quality.get('source_hashes') != current or quality.get('base_source_hashes') != base.get('source_hashes'):
            raise ValueError('quality delta source snapshot missing/stale')
        changes = completed_quality_delta_changes(base['source_hashes'], current)
        if quality.get('changes') != changes:
            raise ValueError('quality delta exact changed file/hash list mismatch')
        commands = completed_quality_delta_commands(changes)
        if sorted(g['id'] for g in quality['gates']) != sorted(commands):
            raise ValueError('full affected package replay manifest missing/duplicated')
        for gate in quality['gates']:
            if (gate.get('command') != commands[gate['id']] or gate.get('exit_code') != 0
                    or gate.get('cwd') != str(ROOT) or not gate.get('log')
                    or gate.get('log_sha256') != hashlib.sha256(Path(gate['log']).read_bytes()).hexdigest()):
                raise ValueError('actual successful delta replay command/hash required: ' + gate['id'])
            artifacts.add(str(Path(gate['log']).resolve()))
            if gate['id'] == 'go-cmd':
                replay = completed_quality_go_evidence(gate['log'])
                original = completed_quality_go_evidence(next(g['log'] for g in base['gates'] if g['id'] == 'go'))
                package = 'github.com/SAP/astonish/cmd/astonish'
                prior = {key for key in original.qualified_runs if key[0] == package or key[0].startswith(package + '/')}
                if (not prior or not prior.issubset(replay.qualified_passes)
                        or package not in replay.packages_passed
                        or any(pkg != package and not pkg.startswith(package + '/') for pkg in replay.packages_passed)):
                    raise ValueError('affected package replay lost original test coverage or wrong package')
    # Catch writes during validation as well as during collection.
    if completed_source_hashes() != current:
        raise ValueError('source changed during quality validation')
    return artifacts


def completed_quality_delta_collect(base_path, output_path):
    """Run actual scoped gates, retaining original receipt and every raw log."""
    base_path, output_path = Path(base_path).resolve(), Path(output_path).resolve()
    base_digest = hashlib.sha256(base_path.read_bytes()).hexdigest()
    base = json.loads(base_path.read_text())
    if base.get('schema_version') == 'quality-delta-v1':
        raise ValueError('nested quality delta forbidden')
    completed_quality_base_check(base, set())
    current = completed_source_hashes()
    changes = completed_quality_delta_changes(base['source_hashes'], current)
    gates = []
    if output_path.exists():
        raise ValueError('delta output must be new')
    for identifier, command in completed_quality_delta_commands(changes).items():
        log_path = output_path.with_name(output_path.name + '.' + identifier + '.log')
        print('QUALITY_DELTA_COMMAND', json.dumps(command), flush=True)
        with log_path.open('xb') as log:
            result = subprocess.run(command, cwd=ROOT, stdout=log, stderr=subprocess.STDOUT)
        gates.append(dict(id=identifier, command=command, cwd=str(ROOT), exit_code=result.returncode,
                          log=str(log_path), log_sha256=hashlib.sha256(log_path.read_bytes()).hexdigest()))
        if result.returncode:
            raise ValueError('delta gate failed: ' + identifier + '; raw log: ' + str(log_path))
        if completed_source_hashes() != current:
            raise ValueError('source changed during delta replay; recollect from unchanged original receipt')
    if hashlib.sha256(base_path.read_bytes()).hexdigest() != base_digest:
        raise ValueError('original receipt changed during delta replay')
    delta = dict(schema_version='quality-delta-v1', base_quality=str(base_path), base_sha256=base_digest,
                 base_source_hashes=base['source_hashes'], source_hashes=current, changes=changes, gates=gates)
    with output_path.open('x') as output:
        output.write(json.dumps(delta, sort_keys=True, indent=2) + '\n')
    completed_quality_check(output_path)
    output_path.chmod(0o400)
    print('QUALITY_DELTA_SHA256', hashlib.sha256(output_path.read_bytes()).hexdigest())


def completed_plan_revision(plan_path, verify_command, reason, revision_step='infrastructure-acceptance'):
    """Definition payload only. Never write PLAN or progress/registry state."""
    text = Path(plan_path).read_text()
    metadata = json.loads(re.search(r'## Plan Metadata\n\n```json\n(.*?)\n```', text, re.S)[1])
    def section(title):
        match = re.search(r'^## ' + re.escape(title) + r'\n\n(.*?)(?=^## |\Z)', text, re.M | re.S)
        if not match:
            raise ValueError('missing persisted section: ' + title)
        return match[1].strip()
    steps, group = [], ''
    current = None
    details = []
    for line in section('Phases').splitlines():
        if line.startswith('### ⟳ Parallel group: '):
            group = line.split(': ', 1)[1]
        elif re.match(r'^- \[[ x~!]\] \*\*', line):
            if current:
                current['details'] = '\n'.join(details).strip()
                steps.append(current)
            match = re.fullmatch(r'- \[[ x~!]\] \*\*([^*]+)\*\* — (.+)', line)
            if not match:
                raise ValueError('unrecognized phase header')
            current = dict(name=match[1], description=match[2], parallel_group=group, files=[])
            details = []
        elif line.startswith('  ') and current:
            value = line[2:]
            field = next((key for key in ('Summary', 'Outcome', 'Verify-Kind', 'Verify') if value.startswith(key + ': ')), None)
            if field:
                current[{'Summary': 'summary', 'Outcome': 'outcome', 'Verify': 'verify', 'Verify-Kind': 'verify_kind'}[field]] = value[len(field) + 2:]
            elif value.startswith('- File ('):
                match = re.fullmatch(r'- File \((new|modify|delete)\): (.+)', value)
                if not match:
                    raise ValueError('unrecognized file declaration')
                current['files'].append(dict(kind=match[1], path=match[2]))
            elif not value.startswith('Evidence: '):
                details.append(value)
    if current:
        current['details'] = '\n'.join(details).strip()
        steps.append(current)
    if not steps or len({s['name'] for s in steps}) != len(steps):
        raise ValueError('missing or duplicate persisted phases')
    for step in steps:
        if set(step) != {'name', 'description', 'parallel_group', 'files', 'summary', 'outcome', 'verify', 'verify_kind', 'details'} or not step['details']:
            raise ValueError('incomplete persisted phase')
    target = next(s for s in steps if s['name'] == revision_step)
    target['verify'] = verify_command
    target['details'] += '\nFull owned acceptance executes outside the fixed 10-minute plan recorder cap. The short verifier re-reads every current exact manifest/command/JSONL/scenario and retained binary hash, binds zero parent exits and current source/artifact bytes to an immutable receipt digest, and refuses stale or incomplete evidence; no local gate is removed. Live Kubernetes/PostgreSQL remain explicitly deferred NOT PASS.'
    return dict(action='revise', revision=dict(plan_id=metadata['plan_id'], base_revision=metadata['revision'],
        goal=re.search(r'^\*\*Goal:\*\* (.+)$', text, re.M)[1], reason=reason, requires_approval=False,
        document=dict(context=re.sub(r'^### ', '## ', section('Context'), flags=re.M),
                      verification=section('Verification'), what_not_to_do=section('What Not To Change')), steps=steps))


def completed_evidence_main(argv):
    parser = argparse.ArgumentParser(description='Seal/revalidate completed phase6 evidence; never execute acceptance or edit PLAN')
    parser.add_argument('operation', choices=('seal', 'verify', 'revision', 'collect-quality-delta', 'skip-inventory', 'collect-skip-coverage'))
    parser.add_argument('--coverage-report', type=Path, action='append', default=[])
    parser.add_argument('--extra-gate')
    parser.add_argument('--base-quality', type=Path)
    parser.add_argument('--evidence-kind', choices=('phase6', 'final-integrated', 'employee'), default='phase6')
    parser.add_argument('--employee-report', type=Path)
    parser.add_argument('--employee-exit', type=int)
    parser.add_argument('--baseline', type=Path)
    parser.add_argument('--all', dest='all_report', type=Path)
    parser.add_argument('--quality', type=Path)
    parser.add_argument('--baseline-exit', type=int)
    parser.add_argument('--all-exit', type=int)
    parser.add_argument('--revision-step', default='infrastructure-acceptance')
    parser.add_argument('--receipt', type=Path)
    parser.add_argument('--sha256')
    parser.add_argument('--storage', type=Path)
    parser.add_argument('--file-first', type=Path)
    parser.add_argument('--file-first-transcript', type=Path)
    parser.add_argument('--storage-exit', type=int)
    parser.add_argument('--file-first-exit', type=int)
    parser.add_argument('--plan', type=Path)
    parser.add_argument('--verify-command')
    parser.add_argument('--reason')
    parser.add_argument('--output', type=Path)
    args = parser.parse_args(argv)
    try:
        if args.operation in ('skip-inventory', 'collect-skip-coverage'):
            if not args.quality or (args.operation == 'collect-skip-coverage' and (not args.extra_gate or not args.output)):
                raise ValueError('quality and explicit extra gate/new output required')
            completed_collect_skip_coverage(args.quality, args.coverage_report, args.output,
                args.extra_gate if args.operation == 'collect-skip-coverage' else None)
            return 0
        if args.operation == 'collect-quality-delta':
            if not args.base_quality or not args.output:
                raise ValueError('quality delta collection requires --base-quality and new --output')
            completed_quality_delta_collect(args.base_quality, args.output)
            return 0
        if args.operation == 'revision':
            if not args.plan or not args.verify_command or not args.reason or not args.output or args.output.resolve() == args.plan.resolve():
                raise ValueError('revision requires plan, command, reason and distinct artifact output')
            payload = completed_plan_revision(args.plan, args.verify_command, args.reason, args.revision_step)
            args.output.write_text(json.dumps(payload, indent=2) + '\n')
            print('REVISION_PAYLOAD', args.output)
            return 0
        if not args.receipt:
            raise ValueError('receipt required')
        if args.operation == 'seal':
            if args.evidence_kind == 'employee':
                if args.employee_exit != 0 or not args.employee_report:
                    raise ValueError('direct parent-observed employee all zero exit and report required')
                artifacts = completed_employee_check(args.employee_report, args.quality, args.coverage_report)
                receipt = dict(schema_version=3, evidence_kind='employee',
                    employee_report=str(args.employee_report.resolve()),
                    quality=str(args.quality.resolve()) if args.quality else None,
                    coverage_reports=[str(p.resolve()) for p in args.coverage_report],
                    parent_observed_exits={'employee': 0}, source_hashes=completed_source_hashes(), artifacts=artifacts)
            elif args.evidence_kind == 'final-integrated':
                if (args.baseline_exit != 0 or args.all_exit != 0 or not args.baseline
                        or not args.all_report or not args.quality):
                    raise ValueError('direct parent-observed baseline/all zero exits and quality required')
                artifacts = completed_final_check(args.baseline, args.all_report, args.quality, args.coverage_report)
                receipt = dict(schema_version=2, evidence_kind='final-integrated',
                    baseline=str(args.baseline.resolve()), all_report=str(args.all_report.resolve()),
                    quality=str(args.quality.resolve()), coverage_reports=[str(p.resolve()) for p in args.coverage_report],
                    parent_observed_exits={'baseline': 0, 'all': 0},
                    source_hashes=completed_source_hashes(), artifacts=artifacts)
            else:
                if args.storage_exit != 0 or args.file_first_exit != 0 or not args.storage or not args.file_first:
                    raise ValueError('direct parent-observed full run zero exits and reports required')
                artifacts = completed_phase6_check(args.storage, args.file_first, args.file_first_transcript)
                receipt = dict(schema_version=1, storage=str(args.storage.resolve()), file_first=str(args.file_first.resolve()),
                    transcript=str(args.file_first_transcript.resolve()) if args.file_first_transcript else None,
                    parent_observed_exits={'storage': 0, 'file-first': 0}, source_hashes=completed_source_hashes(), artifacts=artifacts)
            with args.receipt.open('x') as output:
                output.write(json.dumps(receipt, sort_keys=True, indent=2) + '\n')
            args.receipt.chmod(0o400)
            print('COMPLETED_RECEIPT_SHA256', hashlib.sha256(args.receipt.read_bytes()).hexdigest())
        else:
            if not args.sha256 or hashlib.sha256(args.receipt.read_bytes()).hexdigest() != args.sha256:
                raise ValueError('immutable receipt digest mismatch')
            receipt = json.loads(args.receipt.read_text())
            final = args.evidence_kind == 'final-integrated'
            employee_kind = args.evidence_kind == 'employee'
            if (receipt.get('schema_version') != (3 if employee_kind else 2 if final else 1)
                    or receipt.get('parent_observed_exits') != ({'employee': 0} if employee_kind else {'baseline': 0, 'all': 0} if final else {'storage': 0, 'file-first': 0})
                    or ((final or employee_kind) and receipt.get('evidence_kind') != args.evidence_kind)):
                raise ValueError('direct successful parent run attestation missing')
            if receipt['source_hashes'] != completed_source_hashes():
                raise ValueError('current source changed since completed acceptance')
            for path, digest in receipt['artifacts'].items():
                if hashlib.sha256(Path(path).read_bytes()).hexdigest() != digest:
                    raise ValueError('completed artifact hash mismatch: ' + path)
            artifacts = (completed_employee_check(receipt['employee_report'], receipt.get('quality'), receipt.get('coverage_reports', ())) if employee_kind
                         else completed_final_check(receipt['baseline'], receipt['all_report'], receipt['quality'], receipt.get('coverage_reports', ())) if final
                         else completed_phase6_check(receipt['storage'], receipt['file_first'], receipt['transcript']))
            if artifacts != receipt['artifacts']:
                raise ValueError('current manifest artifact set mismatch')
            print(('COMPLETED_EMPLOYEE' if employee_kind else 'COMPLETED_FINAL_INTEGRATED' if final else 'COMPLETED_PHASE6')
                  + '_LOCAL_EVIDENCE_VERIFIED; live Kubernetes/PostgreSQL and paid providers UNVERIFIED NOT PASS')
        return 0
    except (OSError, ValueError, KeyError, TypeError, StopIteration, subprocess.SubprocessError) as error:
        print('COMPLETED_EVIDENCE_BLOCKED:', str(error), file=sys.stderr)
        return 2



# Employee acceptance is a controlled-local tier, not release/deployment proof.
EMPLOYEE_PHASES = ('contracts', 'dispatch', 'delivery', 'latency', 'presentation', 'ownership', 'all')
EMPLOYEE_GATES = {
    'contracts': {
        './pkg/launcher': ['TestBotSharedResearchAdvertisedSchema', 'TestBotSharedResearchToolErrorCorrection',
                           'TestChatRuntimeConfiguredSearchProviderParity', 'TestBotScopedChatConfigStrict',
                           'TestBotSharedSearchFailsClosed', 'TestBotSharedSearchTargetDriftContract'],
        './pkg/api': ['TestBotAgentNonexecutionOutcomeBinding', 'TestBotAgentBridgeNonexecutionConcreteIdentity'],
        './pkg/daemon': ['TestEmployeeOriginalAuthorityExpiryContract',
                         'TestEmployeeOriginalAuthorityExpiryFrozenClockNegativeControl'],
    },
    'dispatch': {
        './pkg/daemon': ['TestBotPromptDispatchMaintenanceBlocked',
                         'TestBotWorkerDispatchCapacitySameBotAndJoinedStop',
                         'TestBotWorkerDispatchMailboxCoalescingOverflowAndStop',
                         'TestBotWorkerDispatchOverflowRediscoverySinglePagePriority',
                         'TestBotWorkerDispatchDrainJoinsAndRejectsLateAdmission',
                         'TestBotWorkerDispatchNotifierTrustedRoutingOnly',
                         'TestBotWorkerDispatchConcurrentNotifyStop',
                         'TestBotWorkerPollRecoversCrashAfterDatabaseReopen',
                         'TestBotWorkerPauseRecoveryAfterDatabaseReopen',
                         'TestBotWorkerResumedBudgetExhausted'],
    },
    'delivery': {
        './pkg/api': ['TestBotEmployeeReadOnlyPublishesWithoutReview', 'TestBotEmployeeAdaptiveAdapterInquiry',
                      'TestBotEmployeeAdaptiveResultSufficiency',
                      'TestBotEmployeeReviewBypassRequiresPositiveReadOnlyResult',
                      'TestBotFileDeliveryHTTP', 'TestBotFileContentPersistenceHTTP',
                      'TestBotFileFirstPublicationSSE', 'TestBotTitleConfirmedLaterQuestionContinuation',
                      'TestBotEmployeeObjectiveInquiryHTTP', 'TestBotEmployeeExplicitFileHTTP',
                      'TestBotInteractiveAuthorityHTTPAcceptance'],
        './pkg/daemon': ['TestBotTitleConfiguredSearchHTTP', 'TestBotTaskScheduleHTTPAcceptance',
                         'TestEmployeeOriginalAuthorityExpiryContract',
                         'TestEmployeeOriginalAuthorityExpiryFrozenClockNegativeControl',
                         'TestBotUncertainEffectCrashHTTPNoReplay', 'TestBotConfiguredSearchOwnerResumeHTTP'],
        './pkg/launcher': ['TestBotAutonomousFetchFinalHomePublication'],
    },
    'latency': {
        './pkg/daemon': ['TestBotPromptDispatchDockerMaintenanceBlocked',
                         'TestBotNewMessageDockerBetweenCallReproduction',
                         'TestBotEnhancedChatNoPythonDocker', 'TestBotEnhancedChatTeamNoPythonDocker',
                         'TestBotAllModeRetainedSessionDocker', 'TestBotDelegatedRetainedSessionDocker'],
    },
    'presentation': {
        './pkg/api': ['TestBotEmployeeObjectiveBrowser', 'TestBotClientStatesSharedVisualBrowserAcceptance',
                      'TestBotConversationPresentationBrowserAcceptance',
                      'TestBotEventsHTTPAcceptance', 'TestBotHistoryStreamHTTPAcceptance'],
        './cmd/astonish': ['TestBotEmployeeObjectivePTY', 'TestBotConversationPresentationPTYAcceptance'],
    },
    'ownership': {
        './pkg/api': ['TestEmployeeWorkerControlHTTPAcceptance',
                      'TestEmployeeArtifactCorrectionHTTPAcceptance',
                      'TestEmployeeConstructionHTTPAcceptance', 'TestEmployeeEfficiencyHTTPAcceptance'],
        './pkg/daemon': ['TestEmployeeOwnershipDockerAcceptance'],
    },
}
EMPLOYEE_SUBTESTS = {
    'TestEmployeeOwnershipDockerAcceptance': ['normal', 'same-worker-correction'],
    'TestEmployeeWorkerControlHTTPAcceptance': [scope + '/' + case
        for scope in ('personal', 'team')
        for case in ('correction', 'stop', 'approval', 'watchdog', 'stop-known')],
    'TestEmployeeArtifactCorrectionHTTPAcceptance': [scope + '/' + media
        for scope in ('personal', 'team') for media in ('text/plain', 'image/png')],
    'TestEmployeeConstructionHTTPAcceptance': ['personal', 'team'],
    'TestEmployeeEfficiencyHTTPAcceptance': ['personal', 'team'],
    'TestEmployeeOriginalAuthorityExpiryContract': ['personal', 'team'] +
        [scope + '/original_expiry' for scope in ('personal', 'team')],
    'TestBotSharedSearchTargetDriftContract': ['model', 'provider', 'credential'],
    'TestBotConfiguredSearchOwnerResumeHTTP': ['personal', 'team', 'personal/credential-drift'] +
        [scope + '/' + drift + '-drift' for scope in ('personal', 'team')
         for drift in ('dispatch-credential', 'extra-tool')],
    'TestBotEmployeeExplicitFileHTTP': ['personal', 'team'],
    'TestBotEmployeeObjectiveInquiryHTTP': [scope + '/adequate-first=' + adequate
        for scope in ('personal', 'team') for adequate in ('false', 'true')],
    'TestBotSharedResearchAdvertisedSchema': ['complete', 'omitted', 'null', 'live-eight', 'live-six'],
    'TestBotSharedSearchFailsClosed': ['missing-factory', 'ambient-secret', 'nil-model', 'factory-error'],
    'TestBotEmployeeAdaptiveResultSufficiency': ['adequate-first', 'non-news', 'read-error', 'no-results',
                                               'useful-partial', 'scheduled', 'latest-owner'],
    'TestBotTitleConfiguredSearchHTTP': [scope + '/missing=' + missing
        for scope in ('personal', 'team') for missing in ('false', 'true')],
    'TestBotPromptDispatchMaintenanceBlocked': ['personal', 'team'],
    'TestBotEmployeeObjectiveBrowser': ['personal', 'team'],
    'TestBotUncertainEffectCrashHTTPNoReplay': ['personal', 'team'],
    'TestBotTaskScheduleHTTPAcceptance': [scope + '/' + scenario for scope in ('personal', 'team')
        for scenario in ('greeting', 'automatic-capture', 'owner-correction-pin', 'manual',
                         'schedule-three-ticks', 'delete-manual')],
    'TestBotConversationPresentationPTYAcceptance': ['draft', 'active', 'paused'],
}
# Discharged gaps remain mandatory exact test + diagnostic requirements, not
# an unconditional waiver based on a loosely related package pass.
EMPLOYEE_COVERAGE_GAPS = {}
EMPLOYEE_MARKERS = {
    ('./pkg/api', 'TestBotEmployeeObjectiveInquiryHTTP/' + scope + '/adequate-first=' + adequate):
        ('ordinary-chat-compared=true', 'shared-configured-provider=true',
         'final-source-body-equal=true', 'exact-observations=' + ('1' if adequate == 'true' else '3'),
         'Chat-model=' + ('2' if adequate == 'true' else '4'),
         'Bot-model=' + ('2' if adequate == 'true' else '4'))
    for scope in ('personal', 'team') for adequate in ('false', 'true')
}
EMPLOYEE_MARKERS.update({
    ('./pkg/api', 'TestBotEmployeeExplicitFileHTTP/' + scope):
        ('employee-explicit-file=true', 'owner-objective=true', 'shared-chat-loop=true',
         'authorized-write=true', 'trusted-publication=true', 'committed-message=true',
         'exact-immutable-download=true', 'no-replay=true')
    for scope in ('personal', 'team')
})
EMPLOYEE_MARKERS.update({
    ('./pkg/launcher', 'TestBotSharedResearchAdvertisedSchema/live-' + count):
        ('exact-historical-envelope=true', 'original-digest-preserved=true',
         'bridge=configured_search/perplexity_web_search', 'provenance=495.../52daa...',
         'SQL=36263/36268', 'requested=' + requested, 'effective=5')
    for count, requested in (('six', '6'), ('eight', '8'))
})


EMPLOYEE_MARKERS.update({
    ('./pkg/daemon', 'TestEmployeeOwnershipDockerAcceptance/' + case):
        ('OWNERSHIP_LIVE', 'headed-overlay-chromium=true', 'exact-image-inspection=true',
         'scoped-download-digest=true', 'early-artifact=true', 'worker-constructions=1',
         'indexes=3', 'captures=' + captures, 'same-handle=true',
         'wait-provider-dispatches=0', 'after-final-dispatches=0', 'reopened=true',
         'canonical-final=true', 'hydration-once=true', 'commit-client-no-poll=true')
    for case, captures in (('normal', '1'), ('same-worker-correction', '2'))
})
EMPLOYEE_MARKERS.update({
    ('./pkg/api', 'TestEmployeeArtifactCorrectionHTTPAcceptance/' + scope + '/' + media):
        ('OWNERSHIP_CORRECTION', 'constructions=1', 'productions=2', 'inspections=2',
         'employee=8', 'worker=4', 'review=0', 'immutable-download=true')
    for scope in ('personal', 'team') for media in ('text/plain', 'image/png')
})

class EmployeeEvidence(ConsolidationEvidence):
    """Bind diagnostics to exact running package/subcase, never package prose."""
    def __init__(self, required, log, env):
        super().__init__(required, log, env)
        self.observed_markers = {}
        self.active_tests = set()

    def feed(self, line):
        super().feed(line)
        try:
            event = json.loads(line)
        except (ValueError, TypeError):
            return
        if not isinstance(event, dict):
            return
        key = (event.get('Package'), event.get('Test'))
        if event.get('Action') == 'run':
            self.active_tests.add(key)
        if event.get('Action') in ('pass', 'fail', 'skip'):
            self.active_tests.discard(key)
        if event.get('Action') != 'output' or key not in self.active_tests:
            return
        output = event.get('Output', '')
        if not isinstance(output, str):
            return
        for (package, test), markers in EMPLOYEE_MARKERS.items():
            if key != ('github.com/SAP/astonish/' + package.removeprefix('./'), test):
                continue
            for marker in markers:
                if re.search(r'(?<!\S)' + re.escape(marker) + r'(?!\S)', output):
                    self.observed_markers.setdefault(key, set()).add(marker)


def employee_exact_errors(evidence, package, required):
    issues = consolidation_exact_errors(evidence, package, required)
    for (marker_package, test), markers in EMPLOYEE_MARKERS.items():
        if marker_package != package or test not in required:
            continue
        key = ('github.com/SAP/astonish/' + package.removeprefix('./'), test)
        observed = evidence.observed_markers.get(key, set())
        issues += ['missing exact employee diagnostic: ' + key[0] + '/' + test + ': ' + marker
                   for marker in markers if marker not in observed]
    return issues


def employee_required(package, names):
    children = dict(CONSOLIDATION_SUBTESTS)
    for manifest in CONSOLIDATION_CONTROLLER_SUBTESTS.values():
        children.update(manifest)
    children.update(EMPLOYEE_SUBTESTS)
    return names + [name + '/' + child for name in names for child in children.get(name, [])]


def employee_invocation():
    return ['python3', '-B', 'tests/e2eboot/bots_acceptance_driver.py',
            '--stage', 'employee', '--employee-phase', 'all']


def employee_batches(phases):
    """Each mandatory physical parent owns its unchanged 15m Go timeout."""
    for phase in phases:
        for package, names in EMPLOYEE_GATES[phase].items():
            for batch in ([ [name] for name in names ] if phase == 'latency' else [names]):
                yield phase, package, batch


def employee_studio_artifacts():
    version = json.loads((ROOT / 'web/package.json').read_text())['version']
    return sorted(p for p in (ROOT / 'web/dist' / version).rglob('*') if p.is_file())


def completed_employee_check(report_path, quality_path=None, coverage_reports=()):
    report_path = Path(report_path)
    report = json.loads(report_path.read_text())
    if (report.get('schema_version') != 'employee-v1' or report.get('stage') != 'employee'
            or report.get('phase') != 'all' or report.get('status') != 'PASS'
            or report.get('evidence_tier') != 'controlled-local' or report.get('errors')
            or report.get('coverage_gaps') or EMPLOYEE_COVERAGE_GAPS
            or report.get('command') != employee_invocation() or report.get('exit_code') != 0):
        raise ValueError('completed full employee command/context/zero exit required')
    if report.get('source_hashes') != completed_source_hashes():
        raise ValueError('current source changed since employee acceptance')
    if report.get('unverified') != ['live Kubernetes/PostgreSQL', 'paid-provider quality and latency',
                                   'deployment and existing user Bots']:
        raise ValueError('employee live/paid/deployment boundaries must remain unverified')
    artifacts = {str(report_path.resolve()): employee_digest(report_path)}
    def bind(path, digest):
        path = Path(path)
        if employee_digest(path) != digest:
            raise ValueError('employee artifact hash mismatch: ' + str(path))
        artifacts[str(path.resolve())] = digest
    builds = report.get('builds', [])
    if [b.get('id') for b in builds] != ['ui', 'candidate', 'node']:
        raise ValueError('full current employee builds missing/duplicated')
    binaries = {}
    for build in builds:
        name = build['id']; command = build.get('command', [])
        expected = (['npm', '--prefix', 'web', 'run', 'build'] if name == 'ui' else
                    ['go', 'build', '-o', command[3] if len(command) > 3 else '', '.'])
        if build.get('status') != 'PASS' or build.get('exit_code') != 0 or command != expected:
            raise ValueError('employee build command/zero exit missing: ' + name)
        if name != 'ui':
            binary = Path(command[3])
            if binary.name != ('astonish' if name == 'candidate' else 'astonish-node') or not binary.is_absolute():
                raise ValueError('employee exact built binary missing')
            binaries[str(binary)] = name
        bind(build['log'], build['log_sha256'])
    built = report.get('build_artifacts', {})
    studio = employee_studio_artifacts()
    if not studio or set(built) != set(binaries) | {str(p) for p in studio}:
        raise ValueError('exact current employee binary and Studio artifact set required')
    for path, digest in built.items():
        bind(path, digest)
    batches = list(employee_batches(EMPLOYEE_PHASES[:-1]))
    gates = report.get('gates', [])
    if len(gates) != len(batches):
        raise ValueError('full current employee manifest missing/duplicated')
    for gate, (phase, package, names) in zip(gates, batches):
        required = employee_required(package, names)
        if (gate.get('phase') != phase or gate.get('package') != package
                or gate.get('required') != required or gate.get('command') != go_command(package, names)
                or gate.get('status') != 'PASS' or gate.get('exit_code') != 0
                or gate.get('fresh') is not True or gate.get('prerequisites_verified') is not True
                or gate.get('errors')):
            raise ValueError('invalid employee exact gate/zero exit: ' + phase)
        bind(gate['log'], gate['log_sha256'])
        evidence = EmployeeEvidence(required, io.StringIO(), {})
        with Path(gate['log']).open() as raw:
            for line in raw:
                evidence.feed(line)
        issues = employee_exact_errors(evidence, package, required)
        passed = sorted(test for pkg, test in evidence.qualified_passes
                        if pkg == 'github.com/SAP/astonish/' + package.removeprefix('./'))
        if issues or gate.get('passed') != passed:
            raise ValueError('employee raw exact evidence failed: ' + '; '.join(issues or ['passed inventory mismatch']))
    if quality_path:
        quality_artifacts = completed_quality_check(quality_path, coverage_reports)
        for path in quality_artifacts:
            artifacts[path] = employee_digest(path)
    if completed_source_hashes() != report['source_hashes']:
        raise ValueError('source changed during employee validation')
    return artifacts


def employee(args):
    phases = EMPLOYEE_PHASES[:-1] if args.employee_phase == 'all' else (args.employee_phase,)
    env = file_first_env(dict(os.environ))
    report_dir = Path(tempfile.mkdtemp(prefix='astonish-employee-acceptance-'))
    report_path = args.report or report_dir / 'report.json'
    report = dict(schema_version='employee-v1', stage='employee', phase=args.employee_phase,
                  status='BLOCKED', evidence_tier='controlled-local', gates=[],
                  command=employee_invocation() if args.employee_phase == 'all' else
                          employee_invocation()[:-1] + [args.employee_phase], exit_code=None,
                  unverified=['live Kubernetes/PostgreSQL', 'paid-provider quality and latency',
                              'deployment and existing user Bots'], source_hashes=completed_source_hashes())
    started = time.monotonic()
    try:
        # Even a scoped invocation cannot silently waive its physical prerequisites.
        env['ASTONISH_TEST_TASK_CONTINUITY'] = '1'
        issues = file_first_prerequisites(env, defer_kubernetes_postgresql=True)
        if issues:
            report['errors'] = issues
            return 2
        for command in (['docker', 'info', '--format', '{{.ServerVersion}}'],
                        ['docker', 'image', 'inspect', '--format', '{{.Id}}', env['ASTONISH_SANDBOX_IMAGE']]):
            if not run(command, env, timeout=30):
                report['errors'] = ['required physical Docker prerequisite probe failed']
                return 2
        # Isolated config/data roots; inherited credentials/deployment flags were
        # excluded by the allowlist. Test fixtures create their own scoped stores.
        home = report_dir / 'home'
        home.mkdir()
        env.update(XDG_CONFIG_HOME=str(home / 'config'), XDG_DATA_HOME=str(home / 'data'),
                   ASTONISH_TEST_TASK_EXECUTION='1',
                   ASTONISH_BOT_BROWSER_ACCEPTANCE='1', ASTONISH_MEMORY_BROWSER_ACCEPTANCE='1',
                   ASTONISH_MEMORY_BROWSER_PATH=env['ASTONISH_BOT_BROWSER_PATH'])
        builds = [('ui', ['npm', '--prefix', 'web', 'run', 'build']),
                  ('candidate', ['go', 'build', '-o', str(report_dir / 'astonish'), '.']),
                  ('node', ['go', 'build', '-o', str(report_dir / 'astonish-node'), '.'])]
        report['builds'] = []
        for name, command in builds:
            log_path = report_dir / (name + '.log')
            with log_path.open('w') as log:
                capture = EmployeeBuildLog(log)
                ok = run(command, env, capture)
            report['builds'].append(dict(id=name, command=command, status='PASS' if ok else 'FAIL',
                                         exit_code=getattr(capture, 'exit_code', None),
                                         log=str(log_path), log_sha256=employee_digest(log_path)))
            if not ok:
                report['status'] = 'FAIL'
                return 1
        artifacts = [report_dir / 'astonish', report_dir / 'astonish-node']
        artifacts += employee_studio_artifacts()
        if len(artifacts) < 3:
            raise ValueError('current built Studio artifacts missing')
        report['build_artifacts'] = {str(p): employee_digest(p) for p in artifacts}
        for batch_index, (phase, package, names) in enumerate(employee_batches(phases)):
            required = employee_required(package, names)
            command = go_command(package, names)
            log_path = report_dir / (str(batch_index) + '-' + phase + '-' + package.removeprefix('./').replace('/', '-') + '.jsonl')
            gate = dict(phase=phase, package=package, required=required, command=command,
                        status='RUNNING', fresh=True, prerequisites_verified=True, log=str(log_path))
            report['gates'].append(gate)
            with log_path.open('w') as log:
                evidence = EmployeeEvidence(required, log, env)
                ok = run(command, env, evidence)
            errors = employee_exact_errors(evidence, package, required)
            gate.update(status='PASS' if ok and not errors else 'FAIL', errors=errors,
                        exit_code=getattr(evidence, 'exit_code', None),
                        passed=sorted(name for pkg, name in evidence.qualified_passes
                                      if pkg == 'github.com/SAP/astonish/' + package.removeprefix('./')),
                        log_sha256=employee_digest(log_path))
            if not ok or errors:
                report['status'] = 'FAIL'
                return 1
        if completed_source_hashes() != report['source_hashes']:
            report['errors'] = ['source changed during acceptance; recollect current builds and exact evidence']
            return 2
        if args.employee_phase == 'all' and EMPLOYEE_COVERAGE_GAPS:
            report['coverage_gaps'] = dict(EMPLOYEE_COVERAGE_GAPS)
            return 2
        report['status'] = 'PASS'
        report['exit_code'] = 0
        return 0
    except (OSError, ValueError, TimeoutError, subprocess.SubprocessError) as error:
        report['errors'] = [str(error)]
        return 2
    finally:
        if report['exit_code'] is None:
            report['exit_code'] = 1 if report['status'] == 'FAIL' else 2
        report['elapsed_seconds'] = round(time.monotonic() - started, 3)
        report_path.parent.mkdir(parents=True, exist_ok=True)
        report_path.write_text(json.dumps(report, indent=2, sort_keys=True) + '\n')
        print('EMPLOYEE_REPORT', report_path, report['status'], flush=True)


class EmployeeBuildLog:
    def __init__(self, log):
        self.log = log

    def feed(self, line):
        self.log.write(line)
        self.log.flush()

    def errors(self):
        return []


def employee_digest(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


ACTIVE_BOT_GATES = {
    'creation': ('./pkg/store/entstore', ['TestBotActiveCreationContract']),
    'http': ('./pkg/api', ['TestBotActiveCreateHTTPAcceptance', 'TestBotChatFirstConversationHTTPAcceptance',
                           'TestBotProposalRoutesStrictHTTP', 'TestBotSourceIntakeProposalHTTPAcceptance',
                           'TestBotSourceIntakeAdaptiveHTTP', 'TestBotSourceIntakeTemplateHTTP']),
    'schedules': ('./pkg/daemon', ['TestBotAuthorizedScheduleHTTPAcceptance']),
    'resume': ('./pkg/store/entstore', ['TestReviewedConfigurationResumeKeepsSchedulesDisabled',
                                      'TestRoutineResumeAfterPausedResponsibilityUpdate']),
    'cli-pty': ('./cmd/astonish', ['TestBotCLIExplicitIntentSubprocessAcceptance',
                                 'TestBotCLIAndPTYAcceptance', 'TestBotTitleChatPTYAcceptance']),
    'browser': ('./pkg/api', ['TestBotActiveCreationBrowserAcceptance',
                             'TestBotChatFirstOrderedConversationBrowserAcceptance']),
}
ACTIVE_BOT_SCOPED = {'TestBotActiveCreationContract', 'TestBotActiveCreateHTTPAcceptance',
                     'TestBotAuthorizedScheduleHTTPAcceptance', 'TestBotActiveCreationBrowserAcceptance'}


def active_bot_required(names):
    return names + [name + '/' + scope for name in names if name in ACTIVE_BOT_SCOPED
                    for scope in ('personal', 'team')]


def active_bot_status(args):
    """Fresh local contract/client evidence; no upgrade tier or paid provider."""
    if args.checks_only:
        suite = ['python3', '-B', '-m', 'unittest', 'discover', '-s', 'tests/e2eboot',
                 '-p', 'bots_acceptance_driver_test.py', '-k', 'ActiveBotAcceptanceTests']
        ok = run(suite, file_first_env(os.environ))
        print('CHECKS ONLY; no Active Bot behavior or browser journey executed')
        return 0 if ok else 1
    env = file_first_env(os.environ)
    browser = env.get('ASTONISH_BOT_BROWSER_PATH', '')
    report = dict(schema_version=1, stage='active-bot-status', status='BLOCKED', gates=[],
                  unverified=['deployed sandbox and real-provider quality', 'PostgreSQL fresh schema'])
    path = args.report
    if path is None:
        fd, name = tempfile.mkstemp(prefix='astonish-active-bot-', suffix='.json')
        os.close(fd)
        path = Path(name)
    try:
        if not browser or not Path(browser).is_absolute() or not Path(browser).is_file() or not os.access(browser, os.X_OK):
            report['errors'] = ['ASTONISH_BOT_BROWSER_PATH must name an actual absolute executable Chrome path']
            return 2
        with tempfile.TemporaryDirectory(prefix='astonish-active-bot-home-') as home:
            env.update(XDG_CONFIG_HOME=home + '/config', XDG_DATA_HOME=home + '/data',
                       ASTONISH_BOT_BROWSER_ACCEPTANCE='1', ASTONISH_MEMORY_BROWSER_ACCEPTANCE='1',
                       ASTONISH_MEMORY_BROWSER_PATH=browser)
            if not run(['npm', '--prefix', 'web', 'run', 'build'], env):
                report['status'] = 'FAIL'
                report['errors'] = ['current Studio build failed']
                return 1
            for tier, (package, names) in ACTIVE_BOT_GATES.items():
                required = active_bot_required(names)
                evidence = ConsolidationEvidence(required, io.StringIO(), env)
                command = go_command(package, names)
                ok = run(command, env, evidence)
                errors = consolidation_exact_errors(evidence, package, required)
                report['gates'].append(dict(tier=tier, package=package, required=required,
                    command=command, status='PASS' if ok and not errors else 'FAIL', errors=errors,
                    exit_code=getattr(evidence, 'exit_code', None),
                    passed=sorted(name for pkg, name in evidence.qualified_passes
                                  if pkg == 'github.com/SAP/astonish/' + package.removeprefix('./'))))
                if not ok or errors:
                    report['status'] = 'FAIL'
                    return 1
            report['status'] = 'PASS'
            return 0
    except (OSError, ValueError, TimeoutError, subprocess.SubprocessError) as error:
        report['errors'] = [str(error)]
        return 2
    finally:
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(json.dumps(report, indent=2, sort_keys=True) + '\n')
        print('ACTIVE_BOT_REPORT', path, report['status'])


SCOPED_CONTRACTS_GATES = [
    ('chat-tools-download', './pkg/daemon',
     ['TestBotConfiguredBrowserAdmissionHTTP/personal/studio'],
     ['TestBotConfiguredBrowserAdmissionHTTP',
      'TestBotConfiguredBrowserAdmissionHTTP/personal/studio'],
     '^TestBotConfiguredBrowserAdmissionHTTP$/^personal$/^studio$'),
    # Current production Employee admission delegates real tools to private Chat.
    # This existing HTTP/SQLite fixture inspects a real Docker-produced PNG,
    # continues the same Chat, and downloads the immutable original exact bytes.
    # Its children are execution modes, not personal/team scopes. The separate
    # final storage gates retain their full both-scope and zero-start acceptance.
    ('bot-legacy-default', './pkg/daemon',
     ['TestEmployeeInspectedNoChangeFollowupDocker'],
     ['TestEmployeeInspectedNoChangeFollowupDocker',
      'TestEmployeeInspectedNoChangeFollowupDocker/legacy',
      'TestEmployeeInspectedNoChangeFollowupDocker/control'], None),
]


def scoped_contracts(args):
    """Early compatibility gate: existing production HTTP/SQLite fixtures only.

    Chat's artifact transport is controlled; Bot compute and retained-file reads
    use real Docker. No paid model, browser, cluster, global suite or user daemon.
    """
    env = file_first_env(os.environ)
    env['ASTONISH_TEST_DOCKER'] = '1'
    report_dir = Path(tempfile.mkdtemp(prefix='astonish-scoped-contracts-'))
    path = args.report or report_dir / 'report.json'
    report = dict(schema_version='scoped-contracts-v1', stage='scoped-contracts',
                  backend=args.backend, status='BLOCKED', gates=[], errors=[],
                  evidence_tier='production-http-sqlite-controlled-provider',
                  unverified=['live Kubernetes/PostgreSQL', 'paid-provider quality',
                              'physical ordinary Chat artifact transport',
                              'new shared-files storage (legacy-default gate only)'])
    started = time.monotonic()
    try:
        issues = []
        for tool in ('go', 'docker'):
            if not shutil.which(tool, path=env.get('PATH', '')):
                issues.append(tool + ' required on PATH')
        if not env.get('ASTONISH_SANDBOX_IMAGE', '').strip():
            issues.append('ASTONISH_SANDBOX_IMAGE required: existing local image, no pull')
        layers = Path(env.get('ASTONISH_BOT_HOME_TEST_LAYERS', ''))
        if not layers.is_absolute() or not (layers / '@base/rootfs/bin/sh').is_file():
            issues.append('ASTONISH_BOT_HOME_TEST_LAYERS must be absolute and contain @base/rootfs/bin/sh')
        if issues:
            report['errors'] = issues
            return 2
        for command in (['docker', 'info', '--format', '{{.ServerVersion}}'],
                        ['docker', 'image', 'inspect', '--format', '{{.Id}}', env['ASTONISH_SANDBOX_IMAGE']]):
            if not run(command, env, timeout=30):
                report['errors'] = ['required physical Docker prerequisite probe failed']
                return 2
        # Whitelisted environment excludes all deployment flags and credentials.
        # Existing fixtures own and remove only their unique SQLite/config/compute
        # roots. Keep logs in the report directory for strict evidence replay.
        env.update(XDG_CONFIG_HOME=str(report_dir / 'config'),
                   XDG_DATA_HOME=str(report_dir / 'data'))
        for tier, package, names, required, pattern in SCOPED_CONTRACTS_GATES:
            command = go_command(package, names, pattern=pattern)
            log_path = report_dir / (tier + '.jsonl')
            gate = dict(tier=tier, package=package, required=required, command=command,
                        status='RUNNING', fresh=True, prerequisites_verified=True,
                        log=str(log_path))
            report['gates'].append(gate)
            child_env = dict(env)
            if tier == 'chat-tools-download':
                # This go-test process is already isolated and selects one exact
                # child. Avoid the fixture's parent-only subprocess wrapper,
                # which would otherwise expand the scoped selector to its matrix.
                child_env['ASTONISH_TEST_ISOLATED_BOT_WORKFLOW'] = 'TestBotConfiguredBrowserAdmissionHTTP'
            with log_path.open('w') as log:
                evidence = ConsolidationEvidence(required, log, child_env)
                ok = run(command, child_env, evidence)
            errors = consolidation_exact_errors(evidence, package, required)
            gate.update(status='PASS' if ok and not errors else 'FAIL', errors=errors,
                        exit_code=getattr(evidence, 'exit_code', None),
                        log_sha256=employee_digest(log_path),
                        passed=sorted(name for pkg, name in evidence.qualified_passes
                                      if pkg == 'github.com/SAP/astonish/' + package.removeprefix('./')))
            if not ok or errors:
                report['status'] = 'FAIL'
                return 1
        report['status'] = 'PASS'
        return 0
    except (OSError, ValueError, TimeoutError, subprocess.SubprocessError, KeyboardInterrupt) as error:
        report.update(status='FAIL', errors=[redact(str(error), env)])
        return 1
    finally:
        report['elapsed_seconds'] = round(time.monotonic() - started, 3)
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(json.dumps(report, indent=2, sort_keys=True) + '\n')
        print('SCOPED_CONTRACTS_REPORT', path, report['status'], flush=True)


def shared_bot_operation_records(output):
    """Read only exact transport grants; diagnostics are never ownership proof."""
    import re

    def unique_object(pairs):
        value = {}
        for key, item in pairs:
            if key in value:
                raise ValueError('duplicate operation evidence JSON key: ' + key)
            value[key] = item
        return value

    def invalid_constant(value):
        raise ValueError('invalid operation evidence JSON constant: ' + value)

    decoder = json.JSONDecoder(object_pairs_hook=unique_object, parse_constant=invalid_constant)
    operations = []
    marker = 'SHARED_BOT_OPERATION '
    for line in output.splitlines():
        if marker not in line:
            continue
        prefix, payload = line.split(marker, 1)
        if not re.fullmatch(r'\s+bots_live_acceptance\.go:\d+: ', prefix):
            raise ValueError('operation evidence must come from exact live transport log')
        grant, end = decoder.raw_decode(payload)
        if not isinstance(grant, dict):
            raise ValueError('operation evidence grant must be an object')
        trailing = payload[end:]
        if trailing:
            if not trailing.startswith(' request='):
                raise ValueError('unexpected operation evidence diagnostic')
            raw_request = trailing[len(' request='):]
            request, request_end = decoder.raw_decode(raw_request)
            if not isinstance(request, dict) or request_end != len(raw_request):
                raise ValueError('operation evidence diagnostic must be one exact request object')
            if (request.get('op') != grant.get('operation')
                    or hashlib.sha256(raw_request.encode()).hexdigest() != grant.get('request_digest')):
                raise ValueError('operation evidence diagnostic does not match verified grant')
        operations.append(grant)
    return operations


def shared_bot_event_attribution(event, owners, operations, run_id, volume, inspection=None):
    """Fail closed unless exact ownership establishes this create is foreign."""
    attrs = event.get('Actor', {}).get('Attributes', {})
    scope_keys = {owner['scope_key'] for owner in owners}
    identities = {value for owner in owners for value in
                  (owner['bot_id'], owner['home_session_id'], owner['binding']['resource_id'])}
    identities.update(value for operation in operations if 'binding' in operation
                      for key in ('resource_id', 'owner_id')
                      if (value := operation['binding'].get(key)))
    operation_ids = {operation['operation_id'] for operation in operations}
    values = set(attrs.values())
    if (attrs.get('astonish.acceptance.run') == run_id or
            attrs.get('astonish.bot-home.scope') in scope_keys or
            values & (identities | operation_ids) or event.get('Actor', {}).get('ID') == volume):
        return 'owned'
    if inspection:
        if any(mount.get('Name') == volume for mount in inspection.get('Mounts', [])):
            return 'owned'
        labels = inspection.get('Config', {}).get('Labels') or inspection.get('Labels') or {}
        if labels.get('astonish.bot-home.scope') in scope_keys or set(labels.values()) & (identities | operation_ids):
            return 'owned'
    # Reader operation names are random. A different, complete production scope
    # hash is positive foreign attribution, not merely a name/image mismatch.
    if re.fullmatch(r'[0-9a-f]{64}', attrs.get('astonish.bot-home.scope', '')):
        return 'foreign-exact-scope'
    return 'unattributed'


def session_refresh_event_evidence(events, begin_ns, end_ns, operations, run_id, volume, inspections=None):
    """Measure only the exact refresh interval; retain fail-closed ownership evidence."""
    assert 0 < begin_ns < end_ns, 'invalid refresh interval'
    assert all('timeNano' in event for event in events), 'nanosecond event timestamps required'
    measured = [event for event in events if begin_ns <= event['timeNano'] <= end_ns]
    return [dict(event=event, attribution=shared_bot_event_attribution(
        event, [], operations, run_id, volume,
        (inspections or {}).get(event.get('Actor', {}).get('ID')))) for event in measured]


def verify_session_refresh_event_attribution():
    operation = dict(operation_id='operation', binding=dict(resource_id='session', owner_id='user'))
    def event(ns, attrs):
        return dict(timeNano=ns, Actor=dict(ID='id', Attributes=attrs))
    events = [event(99, {'identity': 'session'}),  # legacy/setup outside refresh
              event(101, {'astonish.bot-home.scope': 'b' * 64}),
              event(102, {'identity': 'session'}),
              event(103, {'identity': 'operation'}),
              event(104, {'identity': 'user'}),
              event(105, {'name': 'unknown-reader'}),
              event(111, {'identity': 'session'})]
    evidence = session_refresh_event_evidence(events, 100, 110, [operation], 'run', 'volume')
    assert [item['attribution'] for item in evidence] == [
        'foreign-exact-scope', 'owned', 'owned', 'owned', 'unattributed']
    mounted = session_refresh_event_evidence([events[1]], 100, 110, [operation], 'run', 'volume',
                                            {'id': {'Mounts': [{'Name': 'volume'}]}})
    assert mounted[0]['attribution'] == 'owned'


def verify_shared_bot_event_attribution():
    """Keep own-scope, operation, mount and missing-label rejection in live gate."""
    owner = dict(scope_key='a' * 64, bot_id='bot', home_session_id='session',
                 binding=dict(resource_id='resource'))
    operations = [dict(operation_id='op', binding=dict(resource_id='intake-resource'))]
    def classify(attrs, inspection=None):
        return shared_bot_event_attribution(dict(Actor=dict(ID='id', Attributes=attrs)),
                                            [owner], operations, 'run', 'volume', inspection)
    assert classify({'astonish.bot-home.scope': 'a' * 64}) == 'owned'
    assert classify({'astonish.bot-home.scope': 'b' * 64}) == 'foreign-exact-scope'
    assert classify({'name': 'random-helper'}) == 'unattributed'
    for value in ('op', 'resource', 'intake-resource', 'session', 'bot'):
        assert classify({'identity': value}) == 'owned'
    assert classify({'astonish.acceptance.run': 'run'}) == 'owned'
    assert classify({'astonish.bot-home.scope': 'b' * 64}, {'Mounts': [{'Name': 'volume'}]}) == 'owned'


SHARED_BOT_K8S_FILES_TESTS = (
    'TestBotHomeFilesProtocolErrorOrdering', 'TestBotHomeFilesMissingAndUnsafe',
    'TestBotHomeFilesErrorResponseJoin', 'TestBotHomeFilesRejectMalformedRequestBeforeAPI',
    'TestBotHomeFilesRootIdentity', 'TestBotHomeFilesNoFallbackOrReplay',
    'TestBotHomeFilesMetadataLineParity', 'TestBotHomeFilesRejectForgedContentMetadata',
    'TestBotHomeFilesPrivateProspectiveQuota', 'TestBotHomeFilesPrivateSharedLock',
    'TestBotHomeFilesCancelBlockedUpload', 'TestBotHomeFilesCloseInterruptsPendingJoin',
    'TestBotHomeFilesStreamProtocol', 'TestBotHomeFilesWriteProtocol',
    'TestBotHomeFilesFilesystem', 'TestBotHomeFilesConfinement', 'TestBotHomeFilesRejectBeforeAPI',
    'TestBotHomeFilesWarmNoHelperOrSessionDelete', 'TestBotHomeFilesWarmRejectChangedTarget',
    'TestBotHomeFilesWarmBindingCapability',
)


def shared_bot_exact_test_evidence(log, required):
    events = [json.loads(line) for line in log.splitlines() if line.strip()]
    assert events, 'zero test evidence forbidden'
    assert not any(e.get('Action') in ('skip', 'fail') for e in events), 'skip/failure forbidden'
    for name in required:
        exact = [e for e in events if e.get('Test') == name]
        assert sum(e.get('Action') == 'run' for e in exact) == 1, 'missing/duplicate test run: ' + name
        assert sum(e.get('Action') == 'pass' for e in exact) == 1, 'missing/duplicate test pass: ' + name
    return list(required)


def shared_bot_linux_k8s_tests(command, image, arch, tmp, prefix):
    """Run filesystem regressions in Linux, strictly after the measured Files journey.

    This is an acceptance-owned test process, never a production storage helper.
    Helm rendering remains on the host unless ASTONISH_LINUX_HELM names a Linux
    binary to copy alongside the test executable. No Docker socket is exposed.
    """
    package = './pkg/sandbox/k8s'
    binary = Path(tmp) / 'k8s.test'
    env = dict(os.environ, GOOS='linux', GOARCH=arch, CGO_ENABLED='0')
    command(['go', 'test', '-c', '-o', str(binary), package], timeout=300, env=env)
    assert binary.is_file() and binary.stat().st_size > 0, 'Linux test binary absent'
    helm = os.environ.get('ASTONISH_LINUX_HELM')
    names = list(SHARED_BOT_K8S_FILES_TESTS)
    if helm:
        helm = Path(helm).resolve(strict=True)
        assert helm.is_file(), 'ASTONISH_LINUX_HELM must be a Linux executable'
        names.append('TestBotHomeHelmOptIn')
    regex = '^(' + '|'.join(names) + ')$'
    name = prefix + '-k8s-tests'
    argv = ['docker', 'container', 'create', '--pull=never', '--name=' + name,
            '--label=astonish.acceptance.run=' + prefix, '--network=none', '--cap-drop=ALL',
            '--security-opt=no-new-privileges', '--env=PATH=/:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin',
            '--workdir=/source/pkg/sandbox/k8s', '--entrypoint=/k8s.test', image,
            '-test.v', '-test.count=1', '-test.timeout=3m', '-test.run=' + regex]
    try:
        command(argv, timeout=30)
        # docker cp works with remote daemons and macOS unshared temporary roots;
        # never require a bind of the host repository or daemon socket.
        command(['docker', 'cp', str(binary), name + ':/k8s.test'], timeout=60)
        command(['docker', 'cp', str(ROOT / 'deploy'), name + ':/source/deploy'], timeout=60)
        if helm:
            command(['docker', 'cp', str(helm), name + ':/helm'], timeout=60)
        raw = command(['docker', 'start', '--attach', name], timeout=210)
        state = json.loads(command(['docker', 'inspect', name]))[0]['State']
        assert not state['Running'] and state['ExitCode'] == 0, 'Linux tests exited nonzero or still running'
    finally:
        # A timed-out Docker client does not stop its container automatically.
        subprocess.run(['docker', 'rm', '-f', name], cwd=ROOT,
                       text=True, capture_output=True, timeout=30)
    converted = subprocess.run(['go', 'tool', 'test2json', '-p', 'github.com/SAP/astonish/pkg/sandbox/k8s'],
                               cwd=ROOT, input=raw + '\n', text=True, capture_output=True, timeout=30)
    assert converted.returncode == 0, 'test2json failed: ' + converted.stderr
    passed = shared_bot_exact_test_evidence(converted.stdout, names)
    result = dict(package=package, platform='linux/' + arch, command=argv,
                  passed=passed, go_evidence=converted.stdout, status='PASS',
                  measured_files_requests=False)
    if not helm:
        host_log = command(['go', 'test', package, '-run', '^TestBotHomeHelmOptIn$',
                            '-count=1', '-json', '-timeout=1m'], timeout=90)
        result['host_helm'] = dict(status='PASS', go_evidence=host_log,
            passed=shared_bot_exact_test_evidence(host_log, ['TestBotHomeHelmOptIn']))
    return result


UNIFIED_FILES_CASES = ('service-protocol', 'bot-storage', 'session-compatibility')
UNIFIED_FILES_DRILL_STEPS = ('baseline', 'open_files', 'refresh_and_preview', 'restore_files',
                             'restored_listing', 'restored_preview', 'exact_download', 'no_startup')


def native_files_ready(path):
    """Strict disposable handshake; never accept arbitrary URLs or forged bytes."""
    from urllib.parse import urlsplit
    path = Path(path)
    assert path.stat().st_mode & 0o777 == 0o600, 'readiness must be mode0600'
    data = json.loads(path.read_text())
    assert data.get('schema_version') == 1, 'unknown native readiness schema'
    required = ('bootstrap_url', 'origin', 'org', 'team', 'session_id', 'filename',
                'text', 'download_url', 'sha256')
    assert all(isinstance(data.get(k), str) and data[k] for k in required), 'missing native readiness field'
    origin = urlsplit(data['origin'])
    assert origin.scheme == 'http' and origin.hostname in ('127.0.0.1', 'localhost'), 'fixture must be loopback HTTP'
    assert origin.port and origin.path in ('', '/') and not origin.query and not origin.fragment and not origin.username, 'invalid fixture origin'
    assert data['origin'] == data['origin'].rstrip('/'), 'origin must not have trailing slash'
    bootstrap = urlsplit(data['bootstrap_url'])
    assert (bootstrap.scheme, bootstrap.netloc) == (origin.scheme, origin.netloc), 'bootstrap origin mismatch'
    assert not bootstrap.username and not bootstrap.fragment, 'unsafe bootstrap'
    assert re.fullmatch(r'[A-Za-z0-9_-]+', data['session_id']), 'unsafe session ID'
    assert data['filename'] == 'exact.txt', 'exact fixture filename required'
    assert data['download_url'].startswith('/api/studio/sessions/' + data['session_id'] + '/files/'), 'foreign download binding'
    assert not urlsplit(data['download_url']).netloc, 'download must be relative'
    assert re.fullmatch('[0-9a-f]{64}', data['sha256']), 'bad native digest'
    assert hashlib.sha256(data['text'].encode()).hexdigest() == data['sha256'], 'readiness bytes/digest mismatch'
    chat = data['origin'] + '/#/chat/' + data['session_id']
    assert data.get('chat_url', chat) == chat, 'restore route mismatch'
    data['chat_url'] = chat
    return data


def native_files_remote_config(tmp, origin, org, team):
    """Use the real client remote schema, never the caller's config/token store."""
    assert all(isinstance(v, str) and v for v in (origin, org, team)), 'remote identity missing'
    config = Path(tmp) / 'config' / 'astonish'
    config.mkdir(parents=True, mode=0o700)
    path = config / 'remote.yaml'
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, 'w') as out:
        json.dump(dict(url=origin, org=org, team=team), out)
    return dict(os.environ, XDG_CONFIG_HOME=str(config.parent), SUDO_USER='')


def native_files_event_proof(raw, begin_ns, end_ns, service_id, inspection, *, require_create=True):
    """All-lifetime proof. Unknown, transient, truncated and restart events fail closed.

    There is deliberately no name/scope-hash foreign exemption: no exact foreign
    attribution is established by this isolated fixture, so every other create fails.
    """
    assert 0 < begin_ns < end_ns and re.fullmatch('[0-9a-f]{64}', service_id), 'invalid lifetime identity'
    assert not raw or raw.endswith('\n'), 'truncated Docker event stream'
    rows = [json.loads(line) for line in raw.splitlines() if line.strip()]
    assert len(rows) < 256, 'Docker event history may have truncated (256 event limit)'
    assert all(isinstance(e.get('timeNano'), int) and e.get('Type') == 'container'
               and re.fullmatch('[0-9a-f]{64}', e.get('Actor', {}).get('ID', '')) for e in rows), 'unattributed Docker event'
    measured = [e for e in rows if begin_ns <= e['timeNano'] <= end_ns]
    creates = [e for e in measured if e.get('Action') == 'create']
    assert all(e['Actor']['ID'] == service_id for e in creates), 'compute/helper/unknown or transient container create'
    if require_create:
        assert len(creates) == 1, 'missing/duplicate exact file-service create'
    assert not any(e['Actor']['ID'] == service_id and e.get('Action') in
                   ('die', 'stop', 'kill', 'restart', 'destroy', 'pause', 'oom') for e in measured), 'file service interrupted during fixture lifetime'
    assert inspection.get('Id') == service_id and inspection.get('State', {}).get('Running') is True, 'file-service identity changed or stopped'
    return dict(service_id=service_id, service_running=True, compute_creates=0, helper_creates=0,
                begin_ns=begin_ns, end_ns=end_ns, events=measured)


def native_files_observe(state_path):
    """Read-only CLI subcommand used by the native drill's shell steps."""
    state = json.loads(Path(state_path).read_text())
    os.kill(state['capture_pid'], 0)
    errors = Path(state['capture_errors']).read_text()
    assert not errors, 'lifetime capture failed: ' + errors
    end = time.time_ns()
    def capture(args):
        result = subprocess.run(['docker'] + args, cwd=ROOT, text=True, capture_output=True, timeout=30)
        assert result.returncode == 0, 'Docker observation failed: ' + result.stderr
        return result.stdout
    raw = capture(['events', '--since', str(state['begin_ns'] // 1000000000) + '.' + str(state['begin_ns'] % 1000000000).zfill(9), '--until', str(end // 1000000000) + '.' + str(end % 1000000000).zfill(9),
                   '--filter', 'type=container', '--format', '{{json .}}'])
    snapshot = json.loads(capture(['inspect', state['container']]))[0]
    assert snapshot.get('Name') == '/' + state['container'], 'service name changed'
    assert snapshot.get('Config', {}).get('Labels', {}).get('astonish.acceptance.run') == state['run_id'], 'service ownership changed'
    assert any(m.get('Name') == state['volume'] and m.get('Destination') == '/files' and m.get('Type') == 'volume' and m.get('RW') is True
               for m in snapshot.get('Mounts', [])), 'dedicated persistent volume changed'
    proof = native_files_event_proof(raw, state['begin_ns'], end, state['service_id'], snapshot)
    # Continuous capture and bounded replay independently cover the same interval.
    streamed = Path(state['capture_raw']).read_text()
    stream_proof = native_files_event_proof(streamed, state['begin_ns'], end,
                                          state['service_id'], snapshot)
    key = lambda e: (e['timeNano'], e['Actor']['ID'], e['Action'])
    assert {key(e) for e in proof['events']} <= {key(e) for e in stream_proof['events']}, 'lifetime stream incomplete'
    return proof


def native_files_atomic_done(path, ready, passed):
    path = Path(path)
    receipt = dict(schema_version=1, status='PASS' if passed else 'FAIL',
                   session_id=(ready or {}).get('session_id', ''), sha256=(ready or {}).get('sha256', ''))
    staging = path.with_suffix('.pending')
    fd = os.open(staging, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, 'w') as out:
        json.dump(receipt, out)
    staging.replace(path)


def native_files_held_replay(proc, ready_path, done_path, replay, timeout=180):
    """Hold production Go fixture until replay, signal even failure, then exact join."""
    ready = None
    result = dict(status='FAIL', errors=[], passed=[])
    initiating_error = None
    cleanup_errors = []
    try:
        deadline = time.monotonic() + timeout
        while not Path(ready_path).exists():
            assert proc.poll() is None, 'Go fixture exited before readiness'
            assert time.monotonic() < deadline, 'native fixture readiness timeout'
            time.sleep(.1)
        ready = native_files_ready(ready_path)
        assert proc.poll() is None, 'Go fixture not held for replay'
        result = replay(ready)
    except Exception as exc:
        initiating_error = exc
    finally:
        try:
            native_files_atomic_done(done_path, ready, initiating_error is None and result.get('status') == 'PASS')
        except Exception as exc:
            cleanup_errors.append('completion receipt: ' + str(exc))
        # Join is mandatory even if readiness, replay, or completion signaling failed.
        try:
            code = proc.wait(timeout=60)
            if code != 0:
                cleanup_errors.append('Go fixture/final authenticated readback failed')
        except subprocess.TimeoutExpired:
            proc.terminate()
            try:
                proc.wait(timeout=10)
            except subprocess.TimeoutExpired:
                proc.kill(); proc.wait(timeout=10)
            cleanup_errors.append('Go fixture did not join after completion')
    if initiating_error is not None:
        if cleanup_errors:
            raise AssertionError(str(initiating_error) + '; ' + '; '.join(cleanup_errors)) from initiating_error
        raise initiating_error
    if cleanup_errors:
        if result.get('status') == 'PASS':
            raise AssertionError('; '.join(cleanup_errors))
        result.update(status='FAIL', errors=result.get('errors', []) + cleanup_errors)
    return result


def unified_files_native_fixture(args):
    """Real dedicated Linux file service + held production Studio + native CLI drill."""
    import threading
    import shlex
    import http.client
    evidence = dict(case='native-drill', backend='docker', stage='unified-files', fresh=True,
                    status='FAIL', passed=[], errors=[],
                    unverified=['Kubernetes', 'production agent-tool and shell byte identity'])
    prefix = 'astonish-native-files-' + uuid.uuid4().hex[:12]
    artifacts = Path(tempfile.mkdtemp(prefix=prefix + '-evidence-'))
    evidence['artifacts'] = str(artifacts)
    volume, container = prefix + '-volume', prefix + '-service'
    identity = None
    volume_created = False
    watcher = None
    reader = None
    intentional_stop = threading.Event()
    entry = None
    saved = dict(os.environ)
    def command(argv, timeout=60, env=None):
        p = subprocess.run(argv, cwd=ROOT, env=env, text=True, capture_output=True, timeout=timeout)
        assert p.returncode == 0, ' '.join(argv[:3]) + ': ' + p.stderr[-2000:]
        return p.stdout.strip()
    try:
        cli = Path(os.environ.get('ASTONISH_ACCEPTANCE_CLI', ''))
        assert cli.is_absolute() and cli.is_file() and os.access(cli, os.X_OK), 'absolute candidate ASTONISH_ACCEPTANCE_CLI required'
        image_ref = os.environ.get('ASTONISH_DOCKER_SANDBOX_IMAGE', IMAGE)
        image = command(['docker', 'image', 'inspect', '--format', '{{.Id}}', image_ref])
        info = json.loads(command(['docker', 'image', 'inspect', image]))[0]
        assert info['Id'] == image and info['Architecture'] in ('amd64', 'arm64'), 'inspected existing base required; no pull'
        evidence['image_id'] = image
        with tempfile.TemporaryDirectory(prefix=prefix) as temporary:
            temporary = Path(temporary)
            binary = temporary / 'astonish-linux'
            command(['go', 'build', '-o', str(binary), '.'], timeout=600,
                    env=dict(os.environ, GOOS='linux', GOARCH=info['Architecture'], CGO_ENABLED='0'))
            assert binary.is_file() and binary.stat().st_size, 'candidate service missing'
            evidence['service_binary_sha256'] = hashlib.sha256(binary.read_bytes()).hexdigest()
            raw_path, error_path = artifacts / 'docker-events.jsonl', artifacts / 'docker-events-errors.log'
            raw_path.touch(); error_path.touch()
            event_stderr = (artifacts / 'docker-events-stderr.log').open('w')
            begin = time.time_ns()
            watcher = subprocess.Popen(['docker', 'events', '--since', str(begin // 1000000000) + '.' + str(begin % 1000000000).zfill(9),
                '--filter', 'type=container', '--format', '{{json .}}'], cwd=ROOT,
                stdout=subprocess.PIPE, stderr=event_stderr, text=True)
            def capture_events():
                try:
                    with raw_path.open('a') as raw:
                        for line in watcher.stdout:
                            raw.write(line); raw.flush()
                            event = json.loads(line)
                            assert event.get('timeNano') and event.get('Actor', {}).get('ID'), 'unknown create identity'
                            if event.get('Action') == 'create':
                                ident = event['Actor']['ID']
                                p = subprocess.run(['docker', 'inspect', ident], cwd=ROOT, text=True,
                                                   capture_output=True, timeout=15)
                                # Preserve missing transient inspections; unknown creates
                                # still fail even if already deleted before inspect.
                                (artifacts / ('inspect-' + ident + '.json')).write_text(p.stdout if p.returncode == 0 else json.dumps(dict(error=p.stderr)))
                    if not intentional_stop.is_set():
                        raise AssertionError('Docker lifetime capture reached EOF')
                except Exception as exc:
                    error_path.write_text(str(exc))
            reader = threading.Thread(target=capture_events, daemon=True); reader.start()
            assert watcher.poll() is None, 'events capture not running before creation'
            command(['docker', 'volume', 'create', '--label=astonish.acceptance.run=' + prefix, volume])
            volume_created = True
            key = os.urandom(32).hex()
            identity = command(['docker', 'container', 'create', '--pull=never', '--name=' + container,
                '--label=astonish.acceptance.run=' + prefix, '--cap-drop=ALL', '--security-opt=no-new-privileges',
                '--mount=type=volume,src=' + volume + ',dst=/files', '--publish=127.0.0.1::9394',
                '--env=ASTONISH_FILE_SERVICE_KEY=' + key, '--entrypoint=/service', image,
                'file-service', '--listen=0.0.0.0:9394', '--storage-instance=test-volume', '--audience=test-files'])
            command(['docker', 'cp', str(binary), identity + ':/service'])
            command(['docker', 'start', identity])
            evidence['service_identity'] = identity
            mapping = command(['docker', 'port', identity, '9394/tcp'])
            url = 'http://127.0.0.1:' + mapping.rsplit(':', 1)[1]
            deadline = time.monotonic() + 30
            while True:
                try:
                    conn = http.client.HTTPConnection('127.0.0.1', int(mapping.rsplit(':', 1)[1]), timeout=1)
                    conn.request('GET', '/'); response = conn.getresponse()
                    assert response.status == 404; response.read(); conn.close(); break
                except OSError:
                    assert time.monotonic() < deadline, 'file-service listener timeout'
                    time.sleep(.1)
            state = artifacts / 'observer.json'
            state.write_text(json.dumps(dict(begin_ns=begin, service_id=identity, container=container,
                capture_pid=watcher.pid, capture_raw=str(raw_path), capture_errors=str(error_path),
                run_id=prefix, volume=volume)))
            ready_path, done_path = temporary / 'ready.json', temporary / 'done.json'
            # A fixed test root outside repository; no orphan temporary test source.
            entry = temporary / 'native_files_test.go'
            entry.write_text('package nativefiles_test\nimport ("testing"; boot "github.com/SAP/astonish/tests/e2eboot")\nfunc TestLiveNativeSessionFilesDocker(t *testing.T) { boot.RunSharedBotStorageAcceptance(t) }\n')
            live_env = dict(os.environ, ASTONISH_SHARED_FILES_BACKEND='docker', ASTONISH_SHARED_FILES_CASE='native-drill',
                ASTONISH_SHARED_FILES_URL=url, ASTONISH_SHARED_FILES_KEY=key, ASTONISH_SHARED_FILES_VOLUME=volume,
                ASTONISH_SHARED_FILES_CONTAINER=container, ASTONISH_SANDBOX_IMAGE=image,
                ASTONISH_NATIVE_FILES_READY=str(ready_path), ASTONISH_NATIVE_FILES_DONE=str(done_path))
            go_path = artifacts / 'go-test.jsonl'
            with go_path.open('w') as go_log:
                proc = subprocess.Popen(['go', 'test', '-tags=e2e', str(entry), '-run', '^TestLiveNativeSessionFilesDocker$',
                    '-count=1', '-json', '-timeout=12m'], cwd=ROOT, env=live_env, text=True, stdout=go_log, stderr=subprocess.STDOUT)
                def replay(ready):
                    os.environ.update(UNIFIED_FILES_URL=ready['bootstrap_url'], UNIFIED_FILES_RESTORE_URL=ready['chat_url'],
                        UNIFIED_FILES_ORIGIN=ready['origin'], UNIFIED_FILES_ORG=ready['org'], UNIFIED_FILES_TEAM=ready['team'],
                        UNIFIED_FILES_NAME=ready['filename'], UNIFIED_FILES_TEXT=ready['text'],
                        UNIFIED_FILES_DOWNLOAD_URL=ready['download_url'], UNIFIED_FILES_SHA256=ready['sha256'],
                        UNIFIED_FILES_OBSERVE_COMMAND=shlex.join([sys.executable, str(Path(__file__).resolve()), '--native-files-observe', str(state)]))
                    result = unified_files_native_drill()
                    # Persist raw CLI evidence before Go's FAIL-receipt/final join.
                    (artifacts / 'native-replay.json').write_text(json.dumps(result, indent=2) + '\n')
                    evidence.update(result)
                    return result
                try:
                    evidence.update(native_files_held_replay(proc, ready_path, done_path, replay))
                finally:
                    evidence['go_evidence'] = go_path.read_text()
            shared_bot_exact_test_evidence(evidence['go_evidence'], ['TestLiveNativeSessionFilesDocker'])
            # The exact Go pass includes final authenticated readback before this.
            time.sleep(.2)
            evidence['lifetime'] = native_files_observe(state)
            evidence['lifetime_final_readback_join'] = True
            assert evidence['status'] == 'PASS', 'native drill did not pass'
    except (OSError, AssertionError, ValueError, KeyError, TypeError, subprocess.TimeoutExpired) as exc:
        evidence.update(status='FAIL', errors=evidence.get('errors', []) + [str(exc)])
    finally:
        os.environ.clear(); os.environ.update(saved)
        if watcher:
            intentional_stop.set(); watcher.terminate(); watcher.wait(timeout=10)
            if reader: reader.join(timeout=20)
            event_stderr.close()
            capture_errors = (artifacts / 'docker-events-errors.log').read_text()
            capture_stderr = (artifacts / 'docker-events-stderr.log').read_text()
            if capture_errors or capture_stderr:
                evidence.update(status='FAIL', errors=evidence.get('errors', []) + ['lifetime capture: ' + capture_errors + capture_stderr])
            if reader and reader.is_alive():
                evidence.update(status='FAIL', errors=evidence.get('errors', []) + ['event capture did not join'])
        try:
            if identity:
                obj = json.loads(command(['docker', 'inspect', identity]))[0]
                assert obj['Id'] == identity and obj['Config']['Labels'].get('astonish.acceptance.run') == prefix, 'cleanup ownership changed'
                command(['docker', 'rm', '-f', identity])
            if volume_created:
                obj = json.loads(command(['docker', 'volume', 'inspect', volume]))[0]
                assert obj['Labels'].get('astonish.acceptance.run') == prefix, 'volume cleanup ownership changed'
                command(['docker', 'volume', 'rm', volume])
            evidence['cleanup'] = 'exact labeled owned service and dedicated volume removed; user resources untouched'
        except (OSError, AssertionError, ValueError, KeyError, subprocess.TimeoutExpired) as exc:
            evidence.update(status='FAIL', errors=evidence.get('errors', []) + ['cleanup: ' + str(exc)])
        # Service inspections contain signer env; retain identity/mount evidence only.
        for path in artifacts.glob('inspect-*.json'):
            try:
                rows = json.loads(path.read_text())
                if isinstance(rows, list):
                    for row in rows:
                        row.get('Config', {}).pop('Env', None)
                    path.write_text(json.dumps(rows))
            except ValueError: pass
        (artifacts / 'report.json').write_text(json.dumps(evidence, indent=2) + '\n')
    return evidence


def native_files_observe_k8s(state_path):
    """Read-only Kubernetes observer for the native drill's shell steps.

    Combines the driver's synchronous loss-detecting Pod watch log (catches
    transient creates) with an independent live Pod listing, and proves the
    exact file-service Pod UID is still the running, unrestarted service.
    """
    state = json.loads(Path(state_path).read_text())
    os.kill(state['driver_pid'], 0)
    errors = Path(state['capture_errors']).read_text()
    assert not errors, 'lifetime watch failed: ' + errors
    base = ['kubectl', '--kubeconfig=' + state['kubeconfig'], '--context=' + state['context'], '-n=' + state['namespace']]
    def capture(args):
        result = subprocess.run(base + args, cwd=ROOT, text=True, capture_output=True, timeout=30)
        assert result.returncode == 0, 'Kubernetes observation failed: ' + result.stderr
        return result.stdout
    # The watch starts before the exact file service exists; its own create is
    # the expected single service create, never compute or a helper.
    creates = [c for c in (json.loads(line) for line in Path(state['capture_raw']).read_text().splitlines() if line.strip())
               if c.get('uid') != state['service_id']]
    pods = json.loads(capture(['get', 'pods', '-o=json']))['items']
    service = [p for p in pods if p['metadata']['uid'] == state['service_id']]
    assert len(service) == 1 and service[0]['metadata']['name'] == state['service_name'], 'file-service identity changed'
    statuses = service[0].get('status', {}).get('containerStatuses', [])
    running = (service[0].get('status', {}).get('phase') == 'Running' and len(statuses) == 1 and statuses[0].get('ready') is True
               and statuses[0].get('restartCount') == state['restart_count'] and not service[0]['metadata'].get('deletionTimestamp'))
    assert running, 'file service interrupted during fixture lifetime'
    begin = state['begin_rfc3339']
    late = [p['metadata']['name'] for p in pods if p['metadata']['uid'] != state['service_id'] and p['metadata']['creationTimestamp'] >= begin]
    assert not late, 'compute/helper Pod created during fixture lifetime: ' + ', '.join(late)
    assert not creates, 'compute/helper/transient Pod create observed: ' + ', '.join(c.get('name', '') for c in creates)
    return dict(service_id=state['service_id'], service_running=True, compute_creates=0, helper_creates=0,
                begin_ns=state['begin_ns'], end_ns=time.time_ns(), events=creates)


def unified_files_native_fixture_k8s(args):
    """Real dedicated Kubernetes file service on the RWX claim + held production
    Studio + native CLI drill. Mirrors the Docker fixture; compute never starts."""
    import shlex
    evidence = dict(case='native-drill', backend='k8s', stage='unified-files', fresh=True,
                    status='FAIL', passed=[], errors=[],
                    unverified=['production agent-tool and shell byte identity'])
    prefix = 'astonish-native-files-' + uuid.uuid4().hex[:12]
    artifacts = Path(tempfile.mkdtemp(prefix=prefix + '-evidence-'))
    evidence['artifacts'] = str(artifacts)
    container = prefix + '-service'
    key = os.urandom(32).hex()
    infrastructure = None
    saved = dict(os.environ)
    def command(argv, timeout=60, env=None):
        p = subprocess.run(argv, cwd=ROOT, env=env, text=True, capture_output=True, timeout=timeout)
        assert p.returncode == 0, ' '.join(argv[:3]) + ': ' + p.stderr[-2000:]
        return p.stdout.strip()
    try:
        cli = Path(os.environ.get('ASTONISH_ACCEPTANCE_CLI', ''))
        assert cli.is_absolute() and cli.is_file() and os.access(cli, os.X_OK), 'absolute candidate ASTONISH_ACCEPTANCE_CLI required'
        arch = os.environ['ASTONISH_E2E_ARCH']
        with tempfile.TemporaryDirectory(prefix=prefix) as temporary:
            temporary = Path(temporary)
            binary = temporary / 'astonish-linux'
            command(['go', 'build', '-o', str(binary), '.'], timeout=600,
                    env=dict(os.environ, GOOS='linux', GOARCH=arch, CGO_ENABLED='0'))
            evidence['service_binary_sha256'] = hashlib.sha256(binary.read_bytes()).hexdigest()
            infrastructure = SharedKubernetesInfrastructure(prefix, container, key, evidence)
            raw_path, error_path = artifacts / 'pod-creates.jsonl', artifacts / 'pod-watch-errors.log'
            raw_path.touch(); error_path.touch()
            infrastructure.event_sink, infrastructure.error_sink = str(raw_path), str(error_path)
            # Dedicated namespace must be quiescent before the zero-create watch
            # starts: an earlier case's compute Pod still terminating is not a
            # create by this fixture, but would otherwise be replayed as ADDED.
            deadline = time.time() + 180
            while True:
                leftover = [p['metadata']['name'] for p in json.loads(infrastructure.kubectl(['get', 'pods', '-o=json']))['items']]
                if not leftover:
                    break
                assert time.time() < deadline, 'dedicated namespace not quiescent before fixture: ' + ', '.join(leftover)
                time.sleep(3)
            identity = infrastructure.launch()
            actual = infrastructure.kubectl(['exec', container, '--', 'sha256sum', '/usr/local/bin/astonish-host']).split()[0]
            assert actual == evidence['service_binary_sha256'], 'prebuilt file-service image does not contain exact candidate binary'
            pod = infrastructure.get_pod()
            begin = time.time_ns()
            state = artifacts / 'observer.json'
            state.write_text(json.dumps(dict(begin_ns=begin, begin_rfc3339=time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(begin // 1000000000)),
                service_id=identity, service_name=container, restart_count=pod['status']['containerStatuses'][0]['restartCount'],
                namespace=infrastructure.ns, kubeconfig=os.environ['KUBECONFIG'], context=os.environ['ASTONISH_BOTS_K8S_CONTEXT'],
                driver_pid=os.getpid(), capture_raw=str(raw_path), capture_errors=str(error_path), run_id=prefix)))
            ready_path, done_path = temporary / 'ready.json', temporary / 'done.json'
            entry = temporary / 'native_files_test.go'
            entry.write_text('package nativefiles_test\nimport ("testing"; boot "github.com/SAP/astonish/tests/e2eboot")\nfunc TestLiveNativeSessionFilesK8s(t *testing.T) { boot.RunSharedBotStorageAcceptance(t) }\n')
            live_env = dict(os.environ, ASTONISH_SHARED_FILES_BACKEND='k8s', ASTONISH_SHARED_FILES_CASE='native-drill',
                ASTONISH_SHARED_FILES_URL='http://127.0.0.1:' + str(infrastructure.port), ASTONISH_SHARED_FILES_KEY=key,
                ASTONISH_SHARED_FILES_VOLUME=infrastructure.claim, ASTONISH_SHARED_FILES_CONTAINER=container,
                ASTONISH_SHARED_FILES_K8S_SERVICE=container,
                ASTONISH_NATIVE_FILES_READY=str(ready_path), ASTONISH_NATIVE_FILES_DONE=str(done_path))
            go_path = artifacts / 'go-test.jsonl'
            with go_path.open('w') as go_log:
                proc = subprocess.Popen(['go', 'test', '-tags=e2e', str(entry), '-run', '^TestLiveNativeSessionFilesK8s$',
                    '-count=1', '-json', '-timeout=12m'], cwd=ROOT, env=live_env, text=True, stdout=go_log, stderr=subprocess.STDOUT)
                def replay(ready):
                    os.environ.update(UNIFIED_FILES_URL=ready['bootstrap_url'], UNIFIED_FILES_RESTORE_URL=ready['chat_url'],
                        UNIFIED_FILES_ORIGIN=ready['origin'], UNIFIED_FILES_ORG=ready['org'], UNIFIED_FILES_TEAM=ready['team'],
                        UNIFIED_FILES_NAME=ready['filename'], UNIFIED_FILES_TEXT=ready['text'],
                        UNIFIED_FILES_DOWNLOAD_URL=ready['download_url'], UNIFIED_FILES_SHA256=ready['sha256'],
                        UNIFIED_FILES_OBSERVE_COMMAND=shlex.join([sys.executable, str(Path(__file__).resolve()), '--native-files-observe-k8s', str(state)]))
                    result = unified_files_native_drill()
                    (artifacts / 'native-replay.json').write_text(json.dumps(result, indent=2) + '\n')
                    evidence.update(result)
                    return result
                try:
                    evidence.update(native_files_held_replay(proc, ready_path, done_path, replay))
                finally:
                    evidence['go_evidence'] = go_path.read_text()
            shared_bot_exact_test_evidence(evidence['go_evidence'], ['TestLiveNativeSessionFilesK8s'])
            time.sleep(.2)
            evidence['lifetime'] = native_files_observe_k8s(state)
            evidence['lifetime_final_readback_join'] = True
            assert evidence['status'] == 'PASS', 'native drill did not pass'
    except (OSError, AssertionError, ValueError, KeyError, TypeError, RuntimeError, subprocess.TimeoutExpired) as exc:
        evidence.update(status='FAIL', errors=evidence.get('errors', []) + [str(exc)])
    finally:
        os.environ.clear(); os.environ.update(saved)
        if infrastructure is not None:
            try:
                infrastructure.close()
            except (OSError, AssertionError, ValueError, KeyError, RuntimeError, subprocess.TimeoutExpired) as exc:
                evidence.update(status='FAIL', errors=evidence.get('errors', []) + ['cleanup: ' + str(exc)])
        (artifacts / 'report.json').write_text(json.dumps({k: v for k, v in evidence.items() if k != 'go_evidence'}, indent=2) + '\n')
    return evidence


def unified_files_native_drill():
    """Explicit isolated install and native replay, never automatic source discovery.

    The caller must supply a live authenticated fixture and independent observer.
    The CLI does not interpolate environment variables into browser arguments, so
    render those strings as YAML-safe JSON escapes before native validation.
    """
    inputs = ('UNIFIED_FILES_URL', 'UNIFIED_FILES_NAME', 'UNIFIED_FILES_TEXT',
              'UNIFIED_FILES_DOWNLOAD_URL', 'UNIFIED_FILES_SHA256',
              'UNIFIED_FILES_OBSERVE_COMMAND', 'ASTONISH_ACCEPTANCE_CLI',
              'UNIFIED_FILES_ORIGIN', 'UNIFIED_FILES_ORG', 'UNIFIED_FILES_TEAM', 'UNIFIED_FILES_RESTORE_URL')
    evidence = dict(case='native-drill', status='BLOCKED', passed=[], errors=[], fresh=True)
    missing = [name for name in inputs if not os.environ.get(name)]
    if missing:
        evidence['errors'] = ['live drill prerequisite required: ' + name for name in missing]
        return evidence
    # This bundle embeds values in both YAML scalars and JavaScript string
    # literals. Use the known single-line fixture values, never executable text.
    if any(any(char in os.environ[name] for char in "'\"\\\r\n") for name in inputs[:5] + ('UNIFIED_FILES_RESTORE_URL',)):
        evidence['errors'] = ['native drill fixture strings must be single-line without quotes or backslashes']
        return evidence
    if not re.fullmatch('[0-9a-f]{64}', os.environ['UNIFIED_FILES_SHA256']):
        evidence['errors'] = ['UNIFIED_FILES_SHA256 must be the exact lowercase SHA-256 digest']
        return evidence
    cli = Path(os.environ['ASTONISH_ACCEPTANCE_CLI'])
    if not cli.is_absolute() or not cli.is_file() or not os.access(cli, os.X_OK):
        evidence['errors'] = ['ASTONISH_ACCEPTANCE_CLI must name an absolute built executable']
        return evidence
    source = ROOT / 'tests/scenarios/unified-files-live.yaml'
    evidence['source_sha256'] = hashlib.sha256(source.read_bytes()).hexdigest()
    try:
        documents = re.split(r'^---\s*$', source.read_text(), flags=re.MULTILINE)
        assert len(documents) == 2, 'exact suite and drill documents required'
        for name in inputs[:5] + ('UNIFIED_FILES_RESTORE_URL',):
            value = json.dumps(os.environ[name], ensure_ascii=True)[1:-1].replace("'", r'\u0027')
            documents = [doc.replace('{{' + name + '}}', value) for doc in documents]
        with tempfile.TemporaryDirectory(prefix='astonish-native-files-') as tmp:
            tmp = Path(tmp)
            agents = tmp / 'agents'
            agents.mkdir()
            # Validate outside the CLI discovery directories BEFORE installation.
            suite, drill = tmp / 'suite.yaml', tmp / 'drill.yaml'
            suite.write_text(documents[0])
            drill.write_text(documents[1])
            validator = tmp / 'validate.go'
            validator.write_text('''package main
import (
 "fmt"
 "os"
 "github.com/SAP/astonish/pkg/config"
 d "github.com/SAP/astonish/pkg/drill"
)
func main() {
 s,e:=config.LoadAgent(os.Args[1]); if e!=nil { panic(e) }
 t,e:=config.LoadAgent(os.Args[2]); if e!=nil { panic(e) }
 if s.Type!="drill_suite" || t.Type!="drill" || t.Suite!="unified-files-live" { panic("wrong drill bundle") }
 if s.SuiteConfig==nil || s.SuiteConfig.Template!="" { panic("observer drill must not acquire compute") }
 if e=d.ValidateSuite(&d.LoadedSuite{Name:"unified-files-live",Config:s}); e!=nil { panic(e) }
 if e=d.ValidateTest(&d.LoadedTest{Name:"unified-files-check",Config:t}); e!=nil { panic(e) }
 fmt.Println("NATIVE_DRILL_VALIDATED")
}
''')
            validated = subprocess.run(['go', 'run', str(validator), str(suite), str(drill)],
                cwd=ROOT, text=True, capture_output=True, timeout=120)
            assert validated.returncode == 0, 'native validation failed: ' + validated.stderr
            assert validated.stdout.strip() == 'NATIVE_DRILL_VALIDATED'
            (agents / 'unified-files-live.yaml').write_bytes(suite.read_bytes())
            (agents / 'unified-files-check.yaml').write_bytes(drill.read_bytes())
            evidence['validated_and_installed'] = True
            reports = tmp / 'reports'
            env = native_files_remote_config(tmp, os.environ['UNIFIED_FILES_ORIGIN'],
                os.environ['UNIFIED_FILES_ORG'], os.environ['UNIFIED_FILES_TEAM'])
            argv = [str(cli), 'drill', 'run', 'unified-files-live', '--report-dir=' + str(reports)]
            replay = subprocess.run(argv, cwd=tmp, env=env, text=True, capture_output=True, timeout=240)
            evidence.update(command=argv, stdout=replay.stdout, stderr=replay.stderr, returncode=replay.returncode)
            paths = list(reports.glob('*.json'))
            evidence['raw_native_reports'] = {path.name: path.read_text() for path in paths}
            assert replay.returncode == 0, 'native drill replay failed'
            assert len(paths) == 1, 'exact native report required'
            report = json.loads(paths[0].read_text())
            evidence['native_report'] = report
            assert report['suite'] == 'unified-files-live' and report['status'] == 'passed'
            tests = report['tests']
            assert len(tests) == 1 and tests[0]['status'] == 'passed', 'zero/extra/skipped drills forbidden'
            steps = tests[0]['steps']
            assert [step['name'] for step in steps] == list(UNIFIED_FILES_DRILL_STEPS), 'missing/extra native steps'
            assert all(step['status'] == 'passed' for step in steps), 'skipped/warning/error steps forbidden'
            evidence.update(status='PASS', passed=list(UNIFIED_FILES_DRILL_STEPS))
    except (OSError, AssertionError, ValueError, KeyError, TypeError, subprocess.TimeoutExpired) as exc:
        evidence.update(status='FAIL', errors=[str(exc)])
    secret_url = os.environ.get('UNIFIED_FILES_URL', '')
    if secret_url:
        evidence = json.loads(json.dumps(evidence).replace(secret_url, '<disposable-bootstrap-redacted>'))
    return evidence


def shared_kubernetes_preflight(env, *, require_compute=True):
    """No writes until authenticated dedicated storage (and requested compute) probes succeed."""
    issues = []
    required = ('KUBECONFIG', 'ASTONISH_BOTS_K8S_CONTEXT', 'ASTONISH_E2E_SANDBOX_NAMESPACE',
                'ASTONISH_E2E_CONTROL_PLANE_NAMESPACE', 'ASTONISH_E2E_HOMES_PVC',
                'ASTONISH_E2E_FILE_SERVICE_IMAGE', 'ASTONISH_E2E_ARCH',
                'ASTONISH_E2E_FILE_SERVICE_PROTECTED_OWNER')
    compute_required = ('ASTONISH_E2E_LAYERS_PVC', 'ASTONISH_E2E_UPPERS_PVC',
                        'ASTONISH_SANDBOX_IMAGE')
    if require_compute:
        required += compute_required
    for key in required:
        if not env.get(key, '').strip():
            issues.append(key + ' required; no ambient defaults')
    if env.get('ASTONISH_E2E_DEDICATED') != '1' or env.get('ASTONISH_BOTS_K8S_ISOLATED') != '1':
        issues.append('ASTONISH_E2E_DEDICATED=1 and ASTONISH_BOTS_K8S_ISOLATED=1 required')
    path = Path(env.get('KUBECONFIG', ''))
    if not path.is_absolute() or not path.is_file():
        issues.append('absolute dedicated KUBECONFIG file required')
    if env.get('ASTONISH_E2E_SANDBOX_NAMESPACE') != env.get('ASTONISH_E2E_CONTROL_PLANE_NAMESPACE'):
        issues.append('shared PVC requires same explicit sandbox/control-plane namespace')
    if env.get('ASTONISH_E2E_HOMES_PVC') in (env.get('ASTONISH_E2E_LAYERS_PVC'), env.get('ASTONISH_E2E_UPPERS_PVC')):
        issues.append('shared files claim must be separate from overlay claims')
    labels = ('ASTONISH_E2E_SANDBOX_NAMESPACE', 'ASTONISH_E2E_CONTROL_PLANE_NAMESPACE', 'ASTONISH_E2E_HOMES_PVC')
    if require_compute:
        labels += compute_required[:2]
    for key in labels:
        if not re.fullmatch(r'[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?', env.get(key,'')):
            issues.append(key + ' must be an explicit DNS label')
    runtime_class = env.get('ASTONISH_E2E_RUNTIME_CLASS', '')
    if require_compute and runtime_class and (len(runtime_class) > 253 or any(
            not re.fullmatch(r'[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?', label)
            for label in runtime_class.split('.'))):
        issues.append('ASTONISH_E2E_RUNTIME_CLASS must be a DNS subdomain when supplied')
    owner = env.get('ASTONISH_E2E_FILE_SERVICE_PROTECTED_OWNER', '').strip()
    # The claim's protected identity (0:0, or the export's anonymous identity on
    # root-squashed NFS) is operator knowledge, never guessed from the claim.
    match = re.fullmatch(r'(\d{1,10}):(\d{1,10})', owner)
    if owner and (not match or '1000' in match.groups()):
        issues.append('ASTONISH_E2E_FILE_SERVICE_PROTECTED_OWNER must be numeric uid:gid distinct from workload 1000')
    if env.get('ASTONISH_E2E_ARCH') not in ('amd64', 'arm64'):
        issues.append('ASTONISH_E2E_ARCH=amd64|arm64 required')
    if require_compute and env.get('ASTONISH_E2E_RUNTIME_CONTAINMENT') != 'protected-supervisor':
        issues.append('ASTONISH_E2E_RUNTIME_CONTAINMENT=protected-supervisor required; privileged trusted outer and actual supervisor probe remain mandatory')
    if not shutil.which('kubectl', path=env.get('PATH')):
        issues.append('kubectl required')
    if issues:
        return issues
    base = ['kubectl', '--kubeconfig=' + str(path), '--context=' + env['ASTONISH_BOTS_K8S_CONTEXT'], '--request-timeout=15s']
    def capture(args):
        p = subprocess.run(base + args, cwd=ROOT, env=env, text=True, capture_output=True, timeout=30)
        if p.returncode:
            raise OSError('dedicated Kubernetes read-only probe failed: ' + p.stderr[-1000:])
        return p.stdout.strip()
    try:
        ns = env['ASTONISH_E2E_SANDBOX_NAMESPACE']
        namespace = json.loads(capture(['get', 'namespace', ns, '-o=json']))
        # Dedicated opt-in cannot authorize a generic/default/production namespace.
        if namespace.get('metadata', {}).get('labels', {}).get('astonish.acceptance.dedicated') != 'true':
            issues.append('namespace label astonish.acceptance.dedicated=true required')
        claims = ('ASTONISH_E2E_HOMES_PVC',)
        if require_compute:
            claims += compute_required[:2]
        for key in claims:
            pvc = json.loads(capture(['get', 'pvc', '-n', ns, env[key], '-o=json']))
            if pvc.get('status', {}).get('phase') != 'Bound' or 'ReadWriteMany' not in pvc.get('spec', {}).get('accessModes', []):
                issues.append(key + ' must be preprovisioned Bound RWX')
        if require_compute and runtime_class:
            capture(['get', 'runtimeclass', runtime_class, '-o=name'])
        # Storage checks include exec for exact candidate digest/restart, not compute startup.
        permissions = (('create', 'pods'), ('delete', 'pods'), ('get', 'pods'),
                       ('list', 'pods'), ('watch', 'pods'), ('create', 'pods/exec'),
                       ('create', 'pods/portforward'), ('create', 'secrets'), ('delete', 'secrets'),
                       ('create', 'services'), ('delete', 'services'), ('get', 'endpoints'))
        if require_compute:
            permissions += (('create', 'configmaps'), ('delete', 'configmaps'), ('create', 'networkpolicies'))
        # Read-only RBAC checks precede any creation, including watches and exec.
        for verb, resource in permissions:
            if capture(['auth', 'can-i', verb, resource, '-n', ns]) != 'yes':
                issues.append('dedicated RBAC required: ' + verb + ' ' + resource)
    except (OSError, ValueError, subprocess.TimeoutExpired) as exc:
        issues.append(str(exc))
    return issues


class KubernetesExecBridge:
    """Local TCP listener; each connection is piped through `kubectl exec -i
    <pod> -- busybox nc 127.0.0.1 9394`. Exposes the Popen-like poll/terminate/
    wait subset used by the reconnect loop. Creates no Kubernetes objects."""
    def __init__(self, base, pod, port):
        import socket, threading
        self.base, self.pod = base, pod
        self.listener = socket.socket()
        self.listener.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        self.listener.bind(('127.0.0.1', port))
        self.listener.listen(16)
        self.stopped = False
        self.children = []
        self.spare_lock = threading.Lock()
        # Exec setup costs a full API round trip; keep one stream pre-started so
        # short client timeouts measure the service, not kubectl exec startup.
        self.spare = self._spawn()
        threading.Thread(target=self._accept, daemon=True).start()

    def _spawn(self):
        # The pre-started stream waits for one sentinel byte before dialing, so
        # server idle timeouts never close a spare connection.
        proc = subprocess.Popen(self.base + ['exec', '-i', self.pod, '--', '/bin/sh', '-c',
                                'dd bs=1 count=1 of=/dev/null 2>/dev/null && exec /usr/bin/busybox nc 127.0.0.1 9394'],
                                cwd=ROOT, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, bufsize=0)
        self.children.append(proc)
        return proc

    def _accept(self):
        import threading
        while not self.stopped:
            try:
                conn, _ = self.listener.accept()
            except OSError:
                return
            threading.Thread(target=self._serve, args=(conn,), daemon=True).start()

    def _serve(self, conn):
        import threading
        # Each accepted connection must own exactly one exec stream.
        with self.spare_lock:
            proc, self.spare = self.spare, self._spawn()
        if proc.poll() is not None:
            proc = self._spawn()
        try:
            proc.stdin.write(b'\0')
        except OSError:
            conn.close()
            return
        def upstream():
            try:
                while True:
                    b = conn.recv(65536)
                    if not b:
                        break
                    proc.stdin.write(b)
            except OSError:
                pass
            finally:
                try:
                    proc.stdin.close()
                except OSError:
                    pass
        threading.Thread(target=upstream, daemon=True).start()
        try:
            while True:
                b = os.read(proc.stdout.fileno(), 65536)
                if not b:
                    break
                conn.sendall(b)
        except OSError:
            pass
        finally:
            try:
                conn.shutdown(2)
            except OSError:
                pass
            try:
                conn.close()
            except OSError:
                pass
            if proc.poll() is None:
                proc.terminate()
            try:
                proc.wait(timeout=10)
            except subprocess.TimeoutExpired:
                proc.kill()

    def poll(self):
        return 0 if self.stopped else None

    def terminate(self):
        self.stopped = True
        try:
            self.listener.close()
        except OSError:
            pass
        for p in self.children:
            if p.poll() is None:
                p.terminate()

    def wait(self, timeout=None):
        for p in self.children:
            try:
                p.wait(timeout=timeout)
            except subprocess.TimeoutExpired:
                p.kill()
        return 0


class SharedKubernetesInfrastructure:
    """Physical adapter for the common protocol/API acceptance operation sequence.

    Docker-shaped observations are a normalized event schema, never Docker data:
    immutable identity is Pod UID, create events come from a loss-detecting Pod
    watch, deletion is UID/resourceVersion CAS, claims are never deleted.
    """
    def __init__(self, prefix, pod, key, evidence):
        self.prefix, self.pod, self.key, self.evidence = prefix, pod, key, evidence
        self.ns = os.environ['ASTONISH_E2E_SANDBOX_NAMESPACE']
        self.claim = os.environ['ASTONISH_E2E_HOMES_PVC']
        self.base = ['kubectl', '--kubeconfig=' + os.environ['KUBECONFIG'],
                     '--context=' + os.environ['ASTONISH_BOTS_K8S_CONTEXT'], '-n=' + self.ns]
        self.forward = self.watch = None
        self.closed = False
        self.forward_thread = None
        self.uid = self.claim_uid = None
        self.secret_uid = None
        self.service_uid = None
        self.original_service_env = {k: os.environ.get(k) for k in ('ASTONISH_SHARED_FILES_PVC_UID','ASTONISH_SHARED_FILES_SERVICE_UID')}
        self.port = None
        self.created_events = []
        self.watch_errors = []
        self.inspections = {}
        self.lock = __import__('threading').Lock()
        self.watch_thread = None

    def kubectl(self, args, data=None, timeout=90):
        p = subprocess.run(self.base + args, cwd=ROOT, text=True, input=data,
                           stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=timeout)
        if p.returncode:
            raise RuntimeError('dedicated kubectl ' + ' '.join(args[:2]) + ': ' + p.stderr[-2000:])
        return p.stdout.strip()

    def get_pod(self):
        return json.loads(self.kubectl(['get', 'pod', self.pod, '-o=json']))

    def snapshot(self, p):
        labels = p['metadata'].get('labels', {})
        mounts = []
        volumes = {v['name']: v for v in p['spec'].get('volumes', [])}
        for c in p['spec']['containers']:
            for m in c.get('volumeMounts', []):
                v = volumes.get(m['name'], {})
                if 'persistentVolumeClaim' in v:
                    mounts.append(dict(Name=v['persistentVolumeClaim']['claimName'], Destination=m['mountPath'],
                                       Source=m.get('subPath', ''), RW=not m.get('readOnly', False)))
        return dict(Id=p['metadata']['uid'], Config=dict(Labels=labels), Mounts=mounts,
                    kubernetes=dict(namespace=self.ns, name=p['metadata']['name'],
                                    resource_version=p['metadata']['resourceVersion']))

    def start_watch(self):
        import threading
        initial = json.loads(self.kubectl(['get', 'pods', '-o=json']))
        self.watch_rv = initial['metadata']['resourceVersion']

        def open_watch():
            # `kubectl get --watch-only` has no resourceVersion flag; the raw
            # watch API resumes exactly from the last observed version.
            path = '/api/v1/namespaces/%s/pods?watch=1&allowWatchBookmarks=true&resourceVersion=%s' % (self.ns, self.watch_rv)
            return subprocess.Popen(self.base + ['get', '--raw', path], cwd=ROOT, text=True,
                                    stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        self.watch = open_watch()

        def reader():
            # API servers close long watches on their own timeout. Resuming from
            # the last observed resourceVersion keeps the event stream gapless;
            # an expired version (ERROR/410) or a failed reopen stays fatal.
            resumes = 0
            while True:
                decoder, buf = json.JSONDecoder(), ''
                # kubectl emits pretty JSON documents, not JSONL.
                while True:
                    char = self.watch.stdout.read(1)
                    if not char:
                        break
                    buf += char
                    try:
                        obj, n = decoder.raw_decode(buf.lstrip())
                    except ValueError:
                        continue
                    buf = ''
                    self.handle_watch_event(obj)
                if self.closed:
                    return
                with self.lock:
                    failed = bool(self.watch_errors)
                if failed or resumes >= 20:
                    break
                code = self.watch.wait()
                if code != 0:
                    # Transport drop (e.g. connection reset): resuming from the
                    # last observed resourceVersion stays gapless; an expired
                    # version arrives as ERROR/410 and remains fatal above.
                    detail = self.watch.stderr.read()[:400]
                    self.watch_resumes = getattr(self, 'watch_resumes', []) + ['exit %d: %s' % (code, detail)]
                    if resumes >= 20:
                        with self.lock:
                            self.watch_errors.append('Pod watch exited %d: %s' % (code, detail))
                            self.sink_error('Pod watch exited %d: %s' % (code, detail))
                        break
                    time.sleep(1)
                resumes += 1
                self.watch = open_watch()
            if not self.closed:
                with self.lock:
                    self.watch_errors.append('Pod watch reached EOF; zero-create proof unavailable')
                    self.sink_error('Pod watch reached EOF; zero-create proof unavailable')
        self.watch_thread = threading.Thread(target=reader, daemon=True)
        self.watch_thread.start()

    def handle_watch_event(self, obj):
        kind, pod = obj.get('type'), obj.get('object', {})
        with self.lock:
            rv = pod.get('metadata', {}).get('resourceVersion') if kind != 'ERROR' else None
            if rv:
                self.watch_rv = rv
            if kind == 'ERROR':
                self.watch_errors.append(str(pod))
                self.sink_error('watch ERROR: ' + str(pod)[:400])
            elif kind == 'BOOKMARK':
                return
            elif kind == 'ADDED':
                meta = pod.get('metadata', {})
                if not meta.get('uid') or not meta.get('creationTimestamp'):
                    self.watch_errors.append('watch creation identity/timestamp absent')
                    self.sink_error('watch creation identity/timestamp absent')
                    return
                uid = meta['uid']
                labels = meta.get('labels', {})
                # Dedicated namespaces admit no unrelated writers. All new
                # objects in a refresh window are rejected, not filtered out.
                event = dict(Type='container', Action='create', timeNano=time.time_ns(),
                             Actor=dict(ID=uid, Attributes=labels), kubernetes=meta)
                self.created_events.append(event)
                self.inspections[uid] = self.snapshot(pod)
                if getattr(self, 'event_sink', None):
                    # Synchronous, flushed per event: a separate observer process
                    # must never miss a transient create before it reads the log.
                    with open(self.event_sink, 'a') as sink:
                        sink.write(json.dumps(dict(uid=uid, name=meta.get('name'), timeNano=event['timeNano'],
                                                   creationTimestamp=meta.get('creationTimestamp'),
                                                   deletionTimestamp=meta.get('deletionTimestamp'))) + '\n')
                        sink.flush(); os.fsync(sink.fileno())

    def sink_error(self, message):
        if getattr(self, 'error_sink', None):
            with open(self.error_sink, 'a') as sink:
                sink.write(message + '\n'); sink.flush()

    def launch(self):
        import socket
        pvc = json.loads(self.kubectl(['get', 'pvc', self.claim, '-o=json']))
        self.claim_uid = pvc['metadata']['uid']
        secret = dict(apiVersion='v1', kind='Secret', metadata=dict(name=self.pod, namespace=self.ns,
                      labels={'astonish.acceptance.run': self.prefix}),
                      stringData={'key': self.key})
        result = json.loads(self.kubectl(['create', '-f=-', '-o=json'], json.dumps(secret)))
        self.secret_uid = result['metadata']['uid']
        spec = dict(apiVersion='v1', kind='Pod', metadata=dict(name=self.pod, namespace=self.ns,
                    labels={'astonish.acceptance.run': self.prefix, 'astonish.acceptance.files': self.pod}), spec=dict(
                    restartPolicy='Always', containers=[dict(name='files',
                    image=os.environ['ASTONISH_E2E_FILE_SERVICE_IMAGE'], imagePullPolicy='IfNotPresent',
                    # Production command shape (`astonish file-service --root=/files ...`)
                    # so retirement can positively identify the configured service.
                    command=['/usr/local/bin/astonish'],
                    args=['file-service', '--root=/files', '--listen=0.0.0.0:9394',
                          '--storage-instance=test-volume', '--audience=test-files'],
                    env=[dict(name='ASTONISH_FILE_SERVICE_KEY', valueFrom=dict(secretKeyRef=dict(name=self.pod,key='key'))),
                         dict(name='ASTONISH_FILE_SERVICE_PROTECTED_OWNER', value=os.environ['ASTONISH_E2E_FILE_SERVICE_PROTECTED_OWNER'].strip())],
                    securityContext=dict(privileged=False, allowPrivilegeEscalation=False, capabilities=dict(drop=['ALL'])),
                    volumeMounts=[dict(name='files', mountPath='/files')],
                    readinessProbe=dict(tcpSocket=dict(port=9394), initialDelaySeconds=1,periodSeconds=1))],
                    volumes=[dict(name='files',persistentVolumeClaim=dict(claimName=self.claim))]))
        pod = json.loads(self.kubectl(['create', '-f=-', '-o=json'], json.dumps(spec)))
        self.uid = pod['metadata']['uid']
        # Exact-pod Service: production retirement identifies the shared-root
        # file service through this Service's endpoint target UID.
        service = dict(apiVersion='v1', kind='Service', metadata=dict(name=self.pod, namespace=self.ns,
                       labels={'astonish.acceptance.run': self.prefix}),
                       spec=dict(selector={'astonish.acceptance.files': self.pod},
                                 ports=[dict(port=9394, targetPort=9394)]))
        result = json.loads(self.kubectl(['create', '-f=-', '-o=json'], json.dumps(service)))
        self.service_uid = result['metadata']['uid']
        self.kubectl(['wait','--for=condition=Ready','pod/'+self.pod,'--timeout=90s'],timeout=100)
        with socket.socket() as s:
            s.bind(('127.0.0.1',0)); self.port = s.getsockname()[1]
        self.start_forward()
        self.start_watch()
        def reconnect():
            while not self.closed:
                if self.forward is not None and self.forward.poll() is not None:
                    self.start_forward()
                time.sleep(.2)
        self.forward_thread = __import__('threading').Thread(target=reconnect, daemon=True)
        self.forward_thread.start()
        os.environ.update(ASTONISH_SHARED_FILES_PVC_UID=self.claim_uid,
                          ASTONISH_SHARED_FILES_SERVICE_UID=self.uid)
        self.evidence.update(kubernetes_namespace=self.ns, pvc_uid=self.claim_uid,
                             service_identity=self.uid, image=os.environ['ASTONISH_E2E_FILE_SERVICE_IMAGE'],
                             protected_owner=os.environ['ASTONISH_E2E_FILE_SERVICE_PROTECTED_OWNER'].strip())
        return self.uid

    def start_forward(self):
        if self.forward is not None:
            self.forward.terminate(); self.forward.wait(timeout=10)
        # kubectl port-forward stalls on multi-megabyte request bodies over some
        # VPN paths; exec stdin/stdout streams reliably. Each local connection is
        # bridged to the service's own loopback listener inside the exact Pod.
        self.forward = KubernetesExecBridge(self.base, self.pod, self.port)

    def restart(self):
        old = self.get_pod()['status']['containerStatuses'][0]['restartCount']
        self.kubectl(['exec',self.pod,'--','/bin/sh','-c','kill -TERM 1'])
        deadline = time.monotonic()+90
        while time.monotonic()<deadline:
            p = self.get_pod()
            assert p['metadata']['uid'] == self.uid, 'service Pod replaced'
            status = p.get('status',{}).get('containerStatuses',[])
            if status and status[0]['restartCount']>old and status[0].get('ready'):
                self.start_forward(); return ''
            time.sleep(1)
        raise RuntimeError('same-UID file-service restart not proven')

    def command(self, argv, timeout):
        args = argv[1:]
        if args[:2] == ['image','inspect']:
            return os.environ['ASTONISH_E2E_ARCH']
        if args[0] == 'version':
            return self.kubectl(['version','-o=json'])
        if args[:2] == ['volume','create']:
            return self.claim  # preflight already proved Bound RWX, never create PVC
        if args[:2] == ['container','create']:
            return self.launch()
        if args[0] in ('cp','start'):
            if args[0] == 'cp':
                # Candidate file service must already be baked into operator image.
                # Compare exact running candidate, do not copy/mutate cluster image.
                binary = Path(args[1])
                actual = self.kubectl(['exec',self.pod,'--','sha256sum','/usr/local/bin/astonish-host']).split()[0]
                assert actual == hashlib.sha256(binary.read_bytes()).hexdigest(), 'prebuilt file-service image does not contain exact candidate binary'
            return ''
        if args[0] == 'port':
            if self.forward.poll() is not None:
                self.start_forward()
            return '127.0.0.1:' + str(self.port)
        if args[0] == 'restart':
            return self.restart()
        if args[:2] == ['volume','inspect']:
            p = json.loads(self.kubectl(['get','pvc',self.claim,'-o=json']))
            assert p['metadata']['uid'] == self.claim_uid, 'shared PVC changed/removed'
            return json.dumps(p)
        if args[0] == 'inspect':
            ident = args[1]
            if ident == self.pod:
                p = self.get_pod()
                assert p['metadata']['uid'] == self.uid
                snapshot = self.snapshot(p)
            else:
                snapshot = self.inspections.get(ident)
                if snapshot is None:
                    raise RuntimeError('unknown Kubernetes UID observation')
            if '--format' in args:
                return snapshot['Id']
            return json.dumps([snapshot])
        if args[0] == 'events':
            # A live watch must still be connected; EOF/410 cannot prove zero.
            assert self.watch.poll() is None and not self.watch_errors, 'Pod create watch failed: ' + str(self.watch_errors)
            self.kubectl(['get', 'pods', '-o=json'])
            time.sleep(.3)
            since = int(args[args.index('--since')+1])*1000000000
            until = int(args[args.index('--until')+1])*1000000000
            with self.lock:
                events = [e for e in self.created_events if since <= e['timeNano'] <= until]
            # Callers apply their exact nanosecond operation windows and reject
            # every owned/unattributed create; whole-second queries are supersets.
            return '\n'.join(json.dumps(e) for e in events)
        if args[0] == 'logs':
            return self.kubectl(['logs',self.pod])
        raise RuntimeError('unsupported Kubernetes physical operation: ' + ' '.join(args[:3]))

    def close(self):
        self.closed = True
        if self.forward_thread:
            self.forward_thread.join(timeout=2)
        # Only own exact random pod/secret, fenced by immutable UID and live RV.
        for kind, uid in (('services',self.service_uid),('pods',self.uid),('secrets',self.secret_uid)):
            if uid:
                obj = json.loads(self.kubectl(['get',kind,self.pod,'-o=json']))
                assert obj['metadata']['uid'] == uid and obj['metadata'].get('labels',{}).get('astonish.acceptance.run') == self.prefix
                opts = dict(apiVersion='v1',kind='DeleteOptions',preconditions=dict(uid=uid,resourceVersion=obj['metadata']['resourceVersion']))
                # kubectl delete cannot express preconditions; authenticated local
                # proxy transmits Kubernetes DeleteOptions directly.
                import urllib.request, socket
                with socket.socket() as s:
                    s.bind(('127.0.0.1',0)); port=s.getsockname()[1]
                proxy = subprocess.Popen(self.base[:3] + ['proxy','--address=127.0.0.1','--port='+str(port)],stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL)
                try:
                    deadline=time.monotonic()+10
                    while True:
                        try:
                            request=urllib.request.Request('http://127.0.0.1:'+str(port)+'/api/v1/namespaces/'+self.ns+'/'+kind+'/'+self.pod,
                                data=json.dumps(opts).encode(),method='DELETE',headers={'Content-Type':'application/json'})
                            with urllib.request.urlopen(request,timeout=10) as response:
                                assert response.status in (200,202)
                            break
                        except __import__('urllib').error.URLError:
                            if time.monotonic()>deadline: raise
                            time.sleep(.1)
                finally:
                    proxy.terminate(); proxy.wait(timeout=10)
        if self.forward:
            self.forward.terminate(); self.forward.wait(timeout=10)
        if self.watch:
            self.watch.terminate(); self.watch.wait(timeout=10)
        for key,value in self.original_service_env.items():
            if value is None: os.environ.pop(key,None)
            else: os.environ[key]=value
        self.evidence['cleanup'] = 'owned Service/Pod/Secret UID+resourceVersion CAS; all PVCs retained'


def unified_backend_aggregate(args):
    """Aggregate exact fresh cases; blocked backend is never a passing skip.

    Probe strict Kubernetes prerequisites first so --backend all cannot rebuild
    already verified Docker surfaces when Kubernetes acceptance is impossible.
    Historical receipts are deliberately not imported as fresh acceptance.
    """
    backends = ('docker', 'k8s') if args.backend == 'all' else (args.backend,)
    cases = ((args.case or 'compute-lifecycle',) if args.stage == 'compute-lifecycle'
             else ((args.case,) if args.case else UNIFIED_FILES_CASES))
    report = dict(schema_version=1, stage=args.stage, backend=args.backend,
                  status='BLOCKED', fresh=True, passed=[], errors=[],
                  gates=[dict(backend=backend, case=case, status='NOT RUN', passed=[], errors=[])
                         for backend in backends for case in cases])
    if args.stage == 'unified-files' and not args.case:
        report['gates'].extend(dict(backend=backend, case='native-drill', status='NOT RUN',
                                    passed=[], errors=[]) for backend in backends)
    try:
        if 'k8s' in backends:
            issues = shared_kubernetes_preflight(dict(os.environ),
                require_compute=any(case not in ('service-protocol', 'bot-storage') for case in cases))
            if issues:
                report['errors'] = issues
                for gate in report['gates']:
                    if gate['backend'] == 'k8s':
                        gate.update(status='BLOCKED', errors=list(issues))
                    else:
                        gate['errors'] = ['not rerun: strict all-backends prerequisite blocked; historical Docker receipts are not imported as fresh evidence']
                return 1
        with tempfile.TemporaryDirectory(prefix='astonish-files-aggregate-') as tmp:
            for gate in report['gates']:
                if gate['case'] == 'native-drill':
                    if gate['backend'] == 'k8s' and not os.environ.get('K8S_UNIFIED_FILES_URL'):
                        # No externally supplied live fixture: own an isolated
                        # file service on the dedicated claim, like Docker.
                        gate.update(unified_files_native_fixture_k8s(args))
                    elif gate['backend'] == 'k8s':
                        overrides = {k.removeprefix('K8S_'): v for k, v in os.environ.items() if k.startswith('K8S_UNIFIED_FILES_')}
                        saved = dict(os.environ)
                        try:
                            for key in list(os.environ):
                                if key.startswith('UNIFIED_FILES_'):
                                    del os.environ[key]
                            os.environ.update(overrides)
                            gate.update(unified_files_native_drill())
                        finally:
                            os.environ.clear(); os.environ.update(saved)
                    else:
                        gate.update(unified_files_native_fixture(args))
                    continue
                child = argparse.Namespace(**vars(args))
                child.case, child.backend = gate['case'], gate['backend']
                child.report = Path(tmp) / (child.backend + '-' + child.case + '.json')
                code = unified_files_service_protocol(child)
                evidence = json.loads(child.report.read_text())
                gate.update(evidence)
                if code != 0 and gate['status'] == 'PASS':
                    gate.update(status='FAIL', errors=['nonzero case exit contradicts passing evidence'])
                if not gate.get('passed') and gate['status'] == 'PASS':
                    gate.update(status='FAIL', errors=['zero case evidence forbidden'])
        statuses = [gate['status'] for gate in report['gates']]
        report['status'] = ('PASS' if all(status == 'PASS' for status in statuses)
                            else 'BLOCKED' if 'BLOCKED' in statuses else 'FAIL')
        report['passed'] = [gate['backend'] + '/' + gate['case'] for gate in report['gates'] if gate['status'] == 'PASS']
        return 0 if report['status'] == 'PASS' else 1
    except (OSError, ValueError, subprocess.TimeoutExpired) as exc:
        report.update(status='FAIL', errors=[str(exc)])
        return 1
    finally:
        if args.report:
            args.report.parent.mkdir(parents=True, exist_ok=True)
            args.report.write_text(json.dumps(report, indent=2) + '\n')
        print(json.dumps(report, indent=2))


def unified_files_service_protocol(args):
    """Production Linux service on an isolated volume; no exec or image mutation."""
    import base64
    import hmac
    import http.client
    import struct
    evidence = {'stage': args.stage, 'case': args.case, 'backend': args.backend or 'docker',
                'status': 'FAIL', 'passed': [], 'errors': [], 'fresh': True}
    if args.stage == 'compute-lifecycle':
        evidence['unverified'] = ['production scripted Chat HTTP', 'Bot durable epoch bridge', 'live Kubernetes']
    k8s = args.backend == 'k8s'
    infrastructure = None
    image_owned = False
    prefix = 'astonish-files-test-' + uuid.uuid4().hex[:12]
    volume, container = prefix + '-volume', prefix + '-service'
    if k8s:
        volume = os.environ.get('ASTONISH_E2E_HOMES_PVC', '')
    def command(argv, timeout=300, env=None):
        if infrastructure is not None and argv[0] == 'docker':
            return infrastructure.command(argv, timeout)
        p = subprocess.run(argv, cwd=ROOT, env=env, text=True, stdout=subprocess.PIPE,
                           stderr=subprocess.STDOUT, timeout=timeout)
        if argv[:2] == ['go', 'test'] and args.case in ('bot-storage', 'session-compatibility', 'compute-lifecycle', 'compute-controller'):
            evidence['go_evidence'] = p.stdout
        if p.returncode:
            raise RuntimeError(' '.join(argv[:4]) + ': ' + p.stdout[-6000:])
        return p.stdout.strip()
    def record(name):
        evidence['passed'].append(name)
    key = os.urandom(32).hex()
    binding = dict(version=1, adapter='shared_files_v1', backend_id='k8s' if k8s else 'docker',
                   storage_instance_id='test-volume', org_id='org', resource_scope='user',
                   owner_id='alice', resource_id=str(uuid.uuid4()), generation=str(uuid.uuid4()))
    def canonical(obj):
        return json.dumps(obj, separators=(',', ':'), ensure_ascii=False).encode()
    def capability(request, owner=None, domain='public', operation_id=None, expiry=None):
        g = dict(protocol='astonish-files-v1', audience='test-files', binding=owner or binding,
                 namespace='sessions', domain=domain, operation=request['op'],
                 operation_id=operation_id or str(uuid.uuid4()),
                 request_digest=hashlib.sha256(canonical(request)).hexdigest(),
                 expires_at=expiry or int(time.time()) + 120)
        b = canonical(g)
        encode = lambda b: base64.urlsafe_b64encode(b).rstrip(b'=')
        return (encode(b) + b'.' + encode(hmac.new(key.encode(), b, hashlib.sha256).digest())).decode(), g
    port = None
    def exact(stream, n):
        b = bytearray()
        while len(b) < n:
            fragment = stream.read(n-len(b))
            if not fragment:
                raise RuntimeError('truncated protocol')
            b.extend(fragment)
        return bytes(b)
    def operation(request, body=b'', approve=True, owner=None, domain='public',
                  token=None, operation_id=None, disconnect=False, held_check=False):
        cap, g = capability(request, owner, domain, operation_id)
        cap = token or cap
        conn = http.client.HTTPConnection('127.0.0.1', port, timeout=20)
        conn.putrequest('POST', '/v1/operation')
        conn.putheader('Transfer-Encoding', 'chunked')
        conn.endheaders()
        # The service answers `Connection: close`; http.client then detaches
        # conn.sock and would auto-reconnect on send. Full-duplex frames must
        # stay on the original socket.
        raw = conn.sock
        def send(b):
            raw.sendall(('%x\r\n' % len(b)).encode() + b + b'\r\n')
        send(canonical(dict(capability=cap, request=request)) + b'\n')
        for i in range(0, len(body), 32768):
            send(body[i:i+32768])
        response = conn.getresponse()
        if response.status != 200:
            conn.close()
            return response.status, b'', None, g
        output = bytearray()
        ready = 0
        while True:
            h = exact(response, 5)
            kind, size = h[0], struct.unpack('!I', h[1:])[0]
            assert size <= 65536, 'unbounded response frame'
            b = exact(response, size)
            if kind == 1:
                output.extend(b)
            elif kind == 2:
                ready += 1
                assert not b, 'malformed READY'
                if not approve:
                    send(b'deny\n')
                else:
                    send(b'commit\n')
                if disconnect:
                    raw.close()
                    conn.close()
                    return 200, bytes(output), None, g
            elif kind == 3:
                terminal = json.loads(b)
                assert terminal['operation_id'] == g['operation_id']
                assert terminal['request_digest'] == g['request_digest']
                raw.sendall(b'0\r\n\r\n')
                assert response.read() == b'', 'trailing terminal bytes'
                raw.close()
                conn.close()
                return 200, bytes(output), terminal, g
            else:
                raise AssertionError('unknown protocol frame')
    created = False
    def wait_listener():
        nonlocal port
        deadline = time.monotonic() + 30
        while time.monotonic() < deadline:
            mapping = command(['docker', 'port', container, '9394/tcp'])
            if mapping:
                port = int(mapping.rsplit(':', 1)[1])
                try:
                    conn = http.client.HTTPConnection('127.0.0.1', port, timeout=1)
                    conn.request('GET', '/')
                    response = conn.getresponse()
                    assert response.status == 404
                    response.read()
                    conn.close()
                    return
                except OSError:
                    pass
            time.sleep(.1)
        raise AssertionError('service listener absent or unhealthy')
    try:
        verify_shared_bot_event_attribution()
        verify_session_refresh_event_attribution()
        evidence['attribution_regression_checks'] = 'PASS'
        if k8s:
            issues = shared_kubernetes_preflight(dict(os.environ),
                require_compute=args.case not in ('service-protocol', 'bot-storage'))
            if issues:
                evidence.update(status='BLOCKED', errors=issues)
                return 1
            infrastructure = SharedKubernetesInfrastructure(prefix, container, key, evidence)
        image = os.environ.get('ASTONISH_SANDBOX_IMAGE', IMAGE)
        if not k8s and os.environ.get('ASTONISH_DOCKER_SANDBOX_IMAGE'):
            # --backend all shares one environment; the Kubernetes candidate is a
            # cluster-architecture image. Docker uses its own explicit local image.
            image = os.environ['ASTONISH_DOCKER_SANDBOX_IMAGE']
        arch = command(['docker', 'image', 'inspect', image, '--format', '{{.Architecture}}'])
        assert arch in ('amd64', 'arm64')
        evidence['docker_server'] = command(['docker', 'version', '--format', '{{.Server.Version}}'])
        with tempfile.TemporaryDirectory(prefix=prefix) as tmp:
            binary = Path(tmp) / 'astonish'
            env = dict(os.environ, GOOS='linux', GOARCH=arch, CGO_ENABLED='0')
            command(['go', 'build', '-o', str(binary), '.'], timeout=600, env=env)
            assert binary.is_file() and binary.stat().st_size > 0
            if not k8s and args.case in ('compute-lifecycle', 'compute-controller'):
                import shutil
                build = Path(tempfile.mkdtemp(prefix=prefix + '-image-'))
                shutil.copy2(binary, build / ('astonish-linux-' + arch))
                entrypoint = command(['go', 'run', './cmd/astonish-sandbox-entrypoint-script'], timeout=120)
                (build / 'astonish-sandbox-entrypoint').write_text(entrypoint + '\n')
                shutil.copytree(ROOT / 'pkg/codeintel/native', build / 'pkg/codeintel/native')
                shutil.copy2(ROOT / 'docker/sandbox-base/Dockerfile', build / 'Dockerfile')
                image = prefix + ':supervisor'
                image_owned = True
                evidence['stage'] = 'compute-lifecycle'
                evidence['build_artifacts'] = {str(p): hashlib.sha256(p.read_bytes()).hexdigest()
                    for p in (build / ('astonish-linux-' + arch), build / 'astonish-sandbox-entrypoint', build / 'Dockerfile')}
                evidence['image_build_log'] = str(build / 'build.log')
                evidence['image_build_context'] = str(build)
                with (build / 'build.log').open('w') as build_log:
                    built = subprocess.run(['docker', 'build', '--platform=linux/' + arch,
                                            '--tag=' + image, str(build)], cwd=ROOT, text=True,
                                           stdout=build_log, stderr=subprocess.STDOUT, timeout=1200)
                if built.returncode:
                    raise RuntimeError('isolated supervisor image build failed; log: ' + str(build / 'build.log'))
                evidence['image'] = image
                evidence['image_id'] = command(['docker', 'image', 'inspect', image, '--format', '{{.Id}}'])
            command(['docker', 'volume', 'create', '--label=astonish.acceptance.run=' + prefix, volume])
            created = True
            service_binary = '/usr/local/bin/astonish-host' if image_owned else '/service'
            identity = command(['docker', 'container', 'create', '--pull=never',
                '--name=' + container, '--label=astonish.acceptance.run=' + prefix, '--cap-drop=ALL', '--security-opt=no-new-privileges',
                '--mount=type=volume,src=' + volume + ',dst=/files',
                '--publish=127.0.0.1::9394', '--env=ASTONISH_FILE_SERVICE_KEY=' + key,
                '--entrypoint=' + service_binary, image, 'file-service', '--listen=0.0.0.0:9394',
                '--storage-instance=test-volume', '--audience=test-files'])
            if not image_owned:
                command(['docker', 'cp', str(binary), container + ':/service'])
            command(['docker', 'start', container])
            evidence['service_identity'] = identity
            wait_listener()
            if args.case in ('compute-lifecycle', 'compute-controller'):
                entry = ROOT / 'tests/e2eboot' / ('compute_live_' + uuid.uuid4().hex + '_test.go')
                try:
                    entry.write_text('//go:build e2e\npackage e2eboot\nimport "testing"\nfunc TestLiveComputeLifecycleDocker(t *testing.T) { RunSharedBotStorageAcceptance(t) }\n')
                    live_env = dict(os.environ, ASTONISH_SHARED_FILES_BACKEND='k8s' if k8s else 'docker', ASTONISH_SHARED_FILES_URL='http://127.0.0.1:' + str(port),
                                    ASTONISH_SHARED_FILES_KEY=key, ASTONISH_SHARED_FILES_VOLUME=volume,
                                    ASTONISH_SHARED_FILES_CONTAINER=container, ASTONISH_SHARED_FILES_K8S_SERVICE=container if k8s else '',
                                    ASTONISH_SHARED_FILES_CASE=args.case, ASTONISH_SANDBOX_IMAGE=image)
                    log = command(['go', 'test', '-tags=e2e', './tests/e2eboot', '-run',
                                   '^TestLiveComputeLifecycleDocker$', '-count=1', '-json', '-timeout=6m'],
                                  timeout=390, env=live_env)
                    events = [json.loads(line) for line in log.splitlines() if line.startswith('{')]
                    test_events = [e for e in events if e.get('Test') == 'TestLiveComputeLifecycleDocker']
                    assert any(e.get('Action') == 'run' for e in test_events), 'exact live test did not run'
                    assert any(e.get('Action') == 'pass' for e in test_events), 'exact live test did not pass'
                    assert not any(e.get('Action') in ('skip', 'fail') for e in events), 'skip/failure forbidden'
                    output = ''.join(e.get('Output', '') for e in test_events)
                    for marker in ('backend-revocation', 'same-physical-new-epoch', 'active-idle-immunity',
                                   'stale-token-fenced', 'idle-stop-resume-files', 'detached-descendants-joined',
                                   'transport-failure-exact-destroy'):
                        assert output.count('COMPUTE_LIFECYCLE ' + marker + '\n') == 1, 'missing/duplicate ' + marker
                        record(marker)
                    evidence['physical_runs'] = [json.loads(line.split('COMPUTE_PHYSICAL ', 1)[1])
                        for line in output.splitlines() if 'COMPUTE_PHYSICAL ' in line]
                    assert len(evidence['physical_runs']) == 3, 'three physical epochs required'
                    assert command(['docker', 'inspect', container, '--format', '{{.Id}}']) == identity
                    evidence['service_identity_after'] = identity
                    if args.case == 'compute-lifecycle':
                        import re
                        begin = re.findall(r'COMPUTE_CHAT_REFRESH_BEGIN absent (\d+)', output)
                        end = re.findall(r'COMPUTE_CHAT_REFRESH_END absent (\d+)', output)
                        assert len(begin) == len(end) == 1, 'absent production refresh window missing'
                        operations = shared_bot_operation_records(output)
                        raw = command(['docker', 'events', '--since', str(int(begin[0]) // 1000000000),
                                       '--until', str(int(end[0]) // 1000000000 + 1),
                                       '--filter=event=create', '--format={{json .}}'])
                        creates = [json.loads(line) for line in raw.splitlines() if line.strip()]
                        assert all('timeNano' in event for event in creates), 'event timestamps missing'
                        inspections = {}
                        for event in creates:
                            if k8s:
                                inspections[event['Actor']['ID']] = infrastructure.inspections[event['Actor']['ID']]
                                continue
                            inspected = subprocess.run(['docker', 'inspect', event['Actor']['ID']], cwd=ROOT,
                                                       text=True, capture_output=True, timeout=30)
                            if inspected.returncode == 0:
                                inspections[event['Actor']['ID']] = json.loads(inspected.stdout)[0]
                            elif 'no such' not in inspected.stderr.lower():
                                raise AssertionError('resource inspection failed: ' + inspected.stderr)
                        attributed = session_refresh_event_evidence(creates, int(begin[0]), int(end[0]),
                                                                   operations, prefix, volume, inspections)
                        evidence['production_absent_refresh'] = attributed
                        assert all(item['attribution'] == 'foreign-exact-scope' for item in attributed), 'file refresh created owned or unattributed compute/helper'
                        required_production = ('chat-http-final-status-no-post-final-dispatch',
                                               'chat-same-physical-fresh-epochs-idle-resume',
                                               'chat-files-absent-zero-creates',
                                               'bot-durable-epoch-bridge',
                                               'bot-final-status-no-post-final-dispatch')
                        missing = []
                        for marker in required_production:
                            if output.count('COMPUTE_PRODUCTION ' + marker + '\n') != 1:
                                missing.append(marker)
                            else:
                                record(marker)
                        evidence['unverified'] = missing + ([] if k8s else ['live Kubernetes'])
                        assert not missing, 'BLOCKED: required production acceptance markers missing: ' + ', '.join(missing)
                        evidence['status'] = 'PASS'
                        return 0
                    evidence['status'] = 'PARTIAL'
                    evidence['unverified'] = ['production scripted Chat HTTP', 'Bot durable epoch bridge', 'live Kubernetes']
                    return 3
                finally:
                    entry.unlink(missing_ok=True)
            if args.case == 'session-compatibility':
                entry = ROOT / 'tests/e2eboot' / ('session_files_' + uuid.uuid4().hex + '_test.go')
                try:
                    entry.write_text('//go:build e2e\npackage e2eboot\nimport "testing"\nfunc TestLiveSessionFilesCompatibility(t *testing.T) { RunSharedBotStorageAcceptance(t) }\n')
                    live_env = dict(os.environ, ASTONISH_SHARED_FILES_BACKEND='k8s' if k8s else 'docker', ASTONISH_SHARED_FILES_URL='http://127.0.0.1:' + str(port),
                                    ASTONISH_SHARED_FILES_KEY=key, ASTONISH_SHARED_FILES_VOLUME=volume,
                                    ASTONISH_SHARED_FILES_CONTAINER=container, ASTONISH_SHARED_FILES_K8S_SERVICE=container if k8s else '',
                                    ASTONISH_SHARED_FILES_CASE='session-compatibility', ASTONISH_SANDBOX_IMAGE=image)
                    log = command(['go', 'test', '-tags=e2e', './tests/e2eboot', '-run',
                                   '^TestLiveSessionFilesCompatibility$', '-count=1', '-json', '-timeout=6m'],
                                  timeout=390, env=live_env)
                    events = [json.loads(line) for line in log.splitlines() if line.startswith('{')]
                    test_events = [e for e in events if e.get('Test') == 'TestLiveSessionFilesCompatibility']
                    assert any(e.get('Action') == 'run' for e in test_events), 'exact test did not run'
                    assert any(e.get('Action') == 'pass' for e in test_events), 'exact test did not pass'
                    assert not any(e.get('Action') in ('skip', 'fail') for e in events), 'skip/failure forbidden'
                    output = ''.join(e.get('Output', '') for e in test_events)
                    for marker in ('binding-admitted-before-runtime', 'shell-to-authorized-api-exact',
                                   'api-to-shell-exact', 'stopped-refresh-exact', 'gone-refresh-exact',
                                   'denial-no-fallback', 'legacy-recorded-resume-retains-rootfs', 'complete'):
                        assert output.count('SESSION_FILES ' + marker + '\n') == 1, 'missing/duplicate ' + marker
                        record(marker)
                    import re
                    operations = shared_bot_operation_records(output)
                    assert operations, 'missing verified session operation ownership'
                    assert all(op['binding']['storage_instance_id'] == 'test-volume' for op in operations)
                    evidence['verified_operations'] = operations
                    windows = []
                    evidence['refresh_windows'] = windows
                    for state in ('stopped', 'gone'):
                        begin = re.findall(r'SESSION_FILES_REFRESH_BEGIN ' + state + r' (\d+)', output)
                        end = re.findall(r'SESSION_FILES_REFRESH_END ' + state + r' (\d+)', output)
                        assert len(begin) == len(end) == 1, 'exact refresh window missing'
                        since, until = str(int(begin[0]) // 1000000000), str(int(end[0]) // 1000000000 + 1)
                        raw = command(['docker', 'events', '--since', since, '--until', until,
                                       '--filter=event=create', '--format={{json .}}'])
                        creates = [json.loads(line) for line in raw.splitlines() if line.strip()]
                        assert all('timeNano' in event for event in creates), 'nanosecond event timestamps required'
                        creates = [event for event in creates if int(begin[0]) <= event['timeNano'] <= int(end[0])]
                        inspections = {}
                        for event in creates:
                            if k8s:
                                inspections[event['Actor']['ID']] = infrastructure.inspections[event['Actor']['ID']]
                                continue
                            inspected = subprocess.run(['docker', 'inspect', event['Actor']['ID']], cwd=ROOT,
                                                       text=True, capture_output=True, timeout=30)
                            if inspected.returncode == 0:
                                inspections[event['Actor']['ID']] = json.loads(inspected.stdout)[0]
                            elif 'no such' not in inspected.stderr.lower():
                                raise AssertionError('resource inspection failed: ' + inspected.stderr)
                        attributed = session_refresh_event_evidence(creates, int(begin[0]), int(end[0]),
                                                                   operations, prefix, volume, inspections)
                        window = dict(state=state, since_ns=begin[0], until_ns=end[0], creates=creates,
                                      event_attribution=attributed,
                                      owned_resource_create_count=sum(e['attribution'] == 'owned' for e in attributed),
                                      unattributed_resource_create_count=sum(e['attribution'] == 'unattributed' for e in attributed),
                                      foreign_resource_create_count=sum(e['attribution'] == 'foreign-exact-scope' for e in attributed))
                        windows.append(window)
                    evidence['owned_resource_create_count'] = sum(w['owned_resource_create_count'] for w in windows)
                    evidence['unattributed_resource_create_count'] = sum(w['unattributed_resource_create_count'] for w in windows)
                    evidence['foreign_resource_create_count'] = sum(w['foreign_resource_create_count'] for w in windows)
                    assert evidence['owned_resource_create_count'] == 0, 'own refresh created compute/helper resources'
                    assert evidence['unattributed_resource_create_count'] == 0, 'refresh create events lack exact foreign ownership proof'
                    assert command(['docker', 'inspect', container, '--format', '{{.Id}}']) == identity
                    evidence['service_identity_after'] = identity
                    record(('kubernetes' if k8s else 'docker') + '-refresh-zero-creates-same-service')
                    # No Linux mock/unit test can substitute for absent team/foreign
                    # authorization or legacy API-read evidence in this live gate.
                    required_security = ('foreign-personal-denied', 'foreign-team-denied',
                                         'revoked-membership-denied', 'legacy-api-read-exact')
                    for marker in required_security:
                        assert output.count('SESSION_FILES ' + marker + '\n') == 1, 'unverified live contract: ' + marker
                        record(marker)
                    evidence['status'] = 'PASS'
                    return 0
                finally:
                    entry.unlink(missing_ok=True)
            if args.case == 'bot-storage':
                # Reuse the production Linux service fixture, not a protocol mock.
                # A transient test entrypoint calls the checked-in acceptance helper.
                entry = ROOT / 'tests/e2eboot' / ('shared_bot_' + uuid.uuid4().hex + '_test.go')
                try:
                    entry.write_text('//go:build e2e\npackage e2eboot\nimport "testing"\nfunc TestSharedBotStorageAcceptance(t *testing.T) { RunSharedBotStorageAcceptance(t) }\n')
                    live_env = dict(os.environ, ASTONISH_SHARED_FILES_BACKEND='k8s' if k8s else 'docker', ASTONISH_SHARED_FILES_URL='http://127.0.0.1:' + str(port),
                                    ASTONISH_SHARED_FILES_KEY=key, ASTONISH_SHARED_FILES_VOLUME=volume,
                                    ASTONISH_SHARED_FILES_CONTAINER=container, ASTONISH_SHARED_FILES_K8S_SERVICE=container if k8s else '')
                    since = str(int(time.time()))
                    log = command(['go', 'test', '-tags=e2e', './tests/e2eboot', '-run',
                                   '^TestSharedBotStorageAcceptance$', '-count=1', '-json', '-timeout=4m'],
                                  timeout=300, env=live_env)
                    evidence['go_evidence'] = log
                    events = [json.loads(line) for line in log.splitlines() if line.startswith('{')]
                    test_events = [e for e in events if e.get('Test') == 'TestSharedBotStorageAcceptance']
                    assert any(e.get('Action') == 'run' for e in test_events), 'exact test did not run'
                    assert any(e.get('Action') == 'pass' for e in test_events), 'exact test did not pass'
                    assert not any(e.get('Action') in ('skip', 'fail') for e in events), 'skip/failure forbidden'
                    output = ''.join(e.get('Output', '') for e in test_events)
                    required = ['http-list-stat-preview-download-no-compute', 'immutable-after-overwrite',
                                'protected-workspace-knowledge-archive-roundtrip', 'knowledge-publication-receipt-exact',
                                'restart-exact-immutable', 'api-sqlite-reopen-exact',
                                'deletion-preserves-sibling-volume']
                    for scope in ('personal', 'team'):
                        for marker in required:
                            assert output.count('SHARED_BOT_STORAGE ' + scope + ' ' + marker + '\n') == 1, 'missing/duplicate ' + scope + ' ' + marker
                            record(scope + '-' + marker)
                    assert output.count('SHARED_BOT_STORAGE complete\n') == 1
                    def records(marker):
                        return [json.loads(line.split(marker, 1)[1]) for line in output.splitlines() if marker in line]
                    owners, operations = records('SHARED_BOT_OWNER '), shared_bot_operation_records(output)
                    evidence['expected_ownership'] = owners
                    evidence['verified_operations'] = operations
                    assert len(owners) == 5 and {o['kind'] for o in owners} == {'sibling', 'personal', 'team', 'personal-restore', 'team-restore'}
                    assert operations, 'missing verified operation ownership'
                    for owner in owners:
                        assert owner['home']['scope']['bot_id'] == owner['bot_id']
                        assert owner['binding']['resource_id'] == owner['home_session_id']
                        assert owner['binding']['storage_instance_id'] == 'test-volume'
                    until = str(int(time.time()) + 1)
                    resources = command(['docker', 'events', '--since', since, '--until', until,
                                         '--filter=event=create', '--format={{json .}}'])
                    creates = [json.loads(line) for line in resources.splitlines() if line.strip()]
                    evidence['container_create_events'] = [e for e in creates if e.get('Type') == 'container']
                    evidence['resource_create_events'] = creates
                    evidence['event_attribution'] = []
                    for event in creates:
                        inspection = None
                        snapshot = infrastructure.inspections[event['Actor']['ID']] if k8s else None
                        if k8s:
                            inspection = snapshot
                        else:
                            inspected = subprocess.run(['docker', 'inspect', event['Actor']['ID']], cwd=ROOT,
                                                       text=True, capture_output=True, timeout=30)
                            if inspected.returncode == 0:
                                inspection = json.loads(inspected.stdout)[0]
                            elif 'no such' not in inspected.stderr.lower():
                                raise AssertionError('resource inspection failed: ' + inspected.stderr)
                        attribution = shared_bot_event_attribution(event, owners, operations, prefix, volume, inspection)
                        evidence['event_attribution'].append(dict(event=event, attribution=attribution,
                            inspection=None if inspection is None else dict(id=inspection.get('Id'),
                                labels=inspection.get('Config', {}).get('Labels', inspection.get('Labels')),
                                mounts=inspection.get('Mounts'))))
                    evidence['owned_resource_create_count'] = sum(e['attribution'] == 'owned' for e in evidence['event_attribution'])
                    evidence['unattributed_resource_create_count'] = sum(e['attribution'] == 'unattributed' for e in evidence['event_attribution'])
                    assert evidence['owned_resource_create_count'] == 0, 'own file journey created compute/helper resources'
                    assert evidence['unattributed_resource_create_count'] == 0, 'create events lack exact foreign ownership proof'
                    service = json.loads(command(['docker', 'inspect', container]))[0]
                    evidence['service_identity_after'] = service['Id']
                    evidence['service_ownership'] = dict(run_id=prefix, volume=volume, container=container,
                        identity=service['Id'], labels=service['Config']['Labels'], mounts=service['Mounts'])
                    assert service['Config']['Labels']['astonish.acceptance.run'] == prefix
                    assert any(m.get('Name') == volume and m.get('Destination') == '/files' for m in service['Mounts'])
                    assert evidence['service_identity_after'] == identity
                    record(('kubernetes' if k8s else 'docker') + '-events-zero-owned-resource-create-same-service')
                    # The Docker event window is closed and exact ownership verified
                    # before acceptance-only Linux test containers are created.
                    if not k8s:
                        evidence['linux_k8s_regressions'] = shared_bot_linux_k8s_tests(
                            command, image, arch, tmp, prefix)
                        record('linux-k8s-files-regressions-and-helm-exact-no-skips')
                    evidence['go_evidence'] = log
                    evidence['status'] = 'PASS'
                    return 0
                finally:
                    entry.unlink(missing_ok=True)
            status, _, terminal, _ = operation({'op': 'ensure'})
            assert status == 200 and terminal['state'] == 'durable'
            record('production-linux-service-started-no-providers')
            payload = (b'WORKSPACE_READY\n{"commit":true}\n' + bytes(range(256))) * 4096
            digest = hashlib.sha256(payload).hexdigest()
            status, _, terminal, write_grant = operation({'op': 'write', 'path': 'hello.bin',
                'size': len(payload), 'create_only': True}, payload)
            assert status == 200 and terminal['state'] == 'durable'
            record('bounded-streaming-create-and-durable-terminal')
            status, output, terminal, _ = operation({'op': 'open', 'path': 'hello.bin',
                'offset': 31, 'length': 65537})
            metadata, data = output.split(b'\n', 1)
            assert status == 200 and terminal['state'] == 'durable' and data == payload[31:31+65537]
            record('exact-ranged-read-binary-markers-not-control')
            status, _, terminal, _ = operation({'op': 'write', 'path': 'hello.bin',
                'size': 3, 'expected': digest}, b'bad', approve=False)
            assert status == 200 and terminal['state'] != 'durable'
            status, output, terminal, _ = operation({'op': 'open', 'path': 'hello.bin'})
            assert output.split(b'\n',1)[1] == payload
            record('revoked-before-approval-preserves-prior-bytes')
            foreign = dict(binding, owner_id='bob')
            status, _, _, _ = operation({'op': 'open', 'path': 'hello.bin'}, owner=foreign)
            assert status != 200
            record('foreign-owner-no-provision-no-fallback')
            for path in ('../private/secret', '/files/v1/orgs/org', 'a/../../private', '../control'):
                status, _, terminal, _ = operation({'op': 'open', 'path': path})
                assert status != 200 or terminal['state'] != 'durable'
            status, _, _, _ = operation({'op': 'open', 'path': 'content-v1/x', 'private': True})
            assert status == 403
            record('traversal-and-private-root-denied')
            good, _ = capability({'op': 'list', 'path': '.'})
            status, _, _, _ = operation({'op': 'list', 'path': '.'}, token=good + 'x')
            assert status == 403
            record('forged-capability-denied')
            cap, _ = capability({'op': 'list', 'path': '.'}, expiry=int(time.time())-1)
            status, _, _, _ = operation({'op': 'list', 'path': '.'}, token=cap)
            assert status == 403
            record('expired-capability-denied')
            _, _, _, lost = operation({'op': 'write', 'path': 'lost.txt', 'size': 4,
                'create_only': True}, b'lost', disconnect=True)
            time.sleep(.2)
            status, _, _, _ = operation({'op': 'write', 'path': 'lost.txt', 'size': 4,
                'create_only': True}, b'lost', operation_id=lost['operation_id'])
            assert status == 409
            record('lost-terminal-exact-operation-no-replay')
            receipt_query = {'op': 'receipt', 'original_digest': lost['request_digest']}
            cap, _ = capability(receipt_query, domain='receipts', operation_id=lost['operation_id'])
            conn = http.client.HTTPConnection('127.0.0.1', port, timeout=20)
            conn.request('POST', '/v1/operation', canonical(dict(capability=cap, request=receipt_query)) + b'\n')
            response = conn.getresponse()
            assert response.status == 200
            saved = json.loads(response.read())
            conn.close()
            assert saved['operation_id'] == lost['operation_id'] and saved['request_digest'] == lost['request_digest']
            assert saved['state'] in ('durable', 'uncertain'), 'lost approval never authorizes replay'
            record('lost-terminal-reconciles-exact-private-receipt')
            for _ in range(5):
                status, _, terminal, _ = operation({'op': 'list', 'path': '.'})
                assert status == 200 and terminal['state'] == 'durable'
            assert command(['docker', 'inspect', container, '--format', '{{.Id}}']) == identity
            record('repeated-refreshes-same-service-zero-compute-or-helpers')
            command(['docker', 'restart', container])
            wait_listener()
            status, output, terminal, _ = operation({'op': 'open', 'path': 'hello.bin'})
            assert status == 200 and output.split(b'\n', 1)[1] == payload
            record('service-restart-exact-persistent-bytes')
            status, output, terminal, _ = operation({'op': 'put', 'size': 6, 'kind': 'artifact'}, b'secret', domain='content')
            assert status == 200 and terminal['state'] == 'durable'
            content = json.loads(output)
            content_path = content['path']
            status, output, terminal, _ = operation({'op': 'open', 'path': content_path, 'private': True}, domain='content')
            assert status == 200 and output.split(b'\n', 1)[1] == b'secret'
            record('protected-immutable-content-exact-bytes')
            task_path = 'tasks/' + str(uuid.uuid4()) + '/state/value'
            status, _, terminal, _ = operation({'op': 'write', 'binding': digest, 'path': task_path, 'data': base64.b64encode(b'private-state').decode()}, domain='workspace')
            assert status == 200 and terminal['state'] == 'durable'
            status, output, terminal, _ = operation({'op': 'read', 'binding': digest, 'path': task_path, 'limit': 100}, domain='workspace')
            assert status == 200 and base64.b64decode(json.loads(output)) == b'private-state'
            status, _, _, _ = operation({'op': 'script', 'binding': digest}, domain='workspace')
            assert status == 403
            record('private-workspace-roundtrip-no-script-capability')
            archive_binding = hashlib.sha256(b'archive-fixture').hexdigest()
            status, output, terminal, _ = operation({'op': 'export', 'binding': archive_binding}, domain='archive')
            assert status == 200 and terminal['state'] == 'durable'
            manifest_raw, archive_bytes = output.split(b'\n', 1)
            manifest = json.loads(manifest_raw)
            destination = dict(binding, generation=str(uuid.uuid4()))
            status, _, terminal, _ = operation({'op': 'ensure'}, owner=destination)
            assert status == 200 and terminal['state'] == 'durable'
            status, _, terminal, _ = operation({'op': 'restore', 'binding': archive_binding, 'manifest': manifest}, archive_bytes, domain='archive', owner=destination)
            assert status == 200 and terminal['state'] == 'durable'
            status, output, terminal, _ = operation({'op': 'open', 'path': 'hello.bin'}, owner=destination)
            assert status == 200 and output.split(b'\n', 1)[1] == payload
            status, output, terminal, _ = operation({'op': 'open', 'path': content_path, 'private': True}, domain='content', owner=destination)
            assert status == 200 and terminal['state'] == 'durable' and output.split(b'\n', 1)[1] == b'secret'
            status, output, terminal, _ = operation({'op': 'read', 'binding': digest, 'path': task_path, 'limit': 100}, domain='workspace', owner=destination)
            assert status == 200 and terminal['state'] == 'durable' and base64.b64decode(json.loads(output)) == b'private-state'
            record('streamed-archive-restore-exact-public-and-private-generation')
            sibling = dict(binding, resource_id=str(uuid.uuid4()), generation=str(uuid.uuid4()))
            status, _, terminal, _ = operation({'op': 'ensure'}, owner=sibling)
            assert status == 200 and terminal['state'] == 'durable'
            status, _, terminal, _ = operation({'op': 'write', 'path': 'sibling.txt', 'size': 4, 'create_only': True}, b'keep', owner=sibling)
            assert status == 200 and terminal['state'] == 'durable'
            status, _, terminal, _ = operation({'op': 'purge'}, domain='archive', approve=False)
            assert status == 200 and terminal['state'] != 'durable'
            status, output, terminal, _ = operation({'op': 'open', 'path': 'hello.bin'})
            assert output.split(b'\n', 1)[1] == payload
            status, _, terminal, _ = operation({'op': 'purge'}, domain='archive')
            assert status == 200 and terminal['state'] == 'durable'
            status, _, _, _ = operation({'op': 'open', 'path': 'hello.bin'})
            assert status == 403
            status, output, terminal, _ = operation({'op': 'open', 'path': 'sibling.txt'}, owner=sibling)
            assert status == 200 and output.split(b'\n', 1)[1] == b'keep'
            command(['docker', 'volume', 'inspect', volume])
            record('guarded-purge-preserves-sibling-and-shared-volume')
            evidence['status'] = 'PASS'
    except Exception as exc:
        evidence['errors'].append(str(exc))
        if created:
            try:
                evidence['service_logs'] = command(['docker', 'logs', container])[-6000:]
            except Exception:
                pass
    finally:
        if infrastructure is not None:
            try:
                infrastructure.close()
            except Exception as exc:
                evidence['status'] = 'FAIL'
                evidence['errors'].append('owned Kubernetes cleanup failed: ' + str(exc))
        if created and not k8s:
            cleanup = subprocess.run(['docker', 'container', 'rm', '--force', container],
                                     stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
            remove = subprocess.run(['docker', 'volume', 'rm', volume],
                                    stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
            if cleanup.returncode or remove.returncode:
                evidence['status'] = 'FAIL'
                evidence['errors'].append('isolated cleanup failed: ' + cleanup.stdout + remove.stdout)
        if image_owned:
            image_cleanup = subprocess.run(['docker', 'image', 'rm', image],
                                           stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
            evidence['image_cleanup'] = dict(returncode=image_cleanup.returncode, output=image_cleanup.stdout)
            if image_cleanup.returncode:
                evidence['status'] = 'FAIL'
                evidence['errors'].append('owned supervisor image cleanup failed: ' + image_cleanup.stdout)
        if args.report:
            args.report.parent.mkdir(parents=True, exist_ok=True)
            args.report.write_text(json.dumps(evidence, indent=2) + '\n')
        print(json.dumps(evidence, indent=2))
        if evidence['status'] == 'PARTIAL':
            return 3
        if evidence['status'] != 'PASS':
            return 1
    return 0 if evidence['status'] == 'PASS' else 1


def main(argv=None):
    arguments = sys.argv[1:] if argv is None else argv
    if arguments and arguments[0] == '--native-files-observe-k8s':
        assert len(arguments) == 2, 'exact observer state required'
        print(json.dumps(native_files_observe_k8s(arguments[1])))
        return 0
    if arguments and arguments[0] == '--native-files-observe':
        assert len(arguments) == 2, 'exact observer state required'
        print(json.dumps(native_files_observe(arguments[1])))
        return 0
    if arguments and arguments[0] == '--completed-evidence':
        return completed_evidence_main(arguments[1:])
    parser = argparse.ArgumentParser(description="Strict Bot release gate; no deployment or credential loading")
    parser.add_argument("--preflight", action="store_true", help="check prerequisites only; not acceptance")
    parser.add_argument("--local-only", action="store_true", help="partial local evidence; always non-release exit 3")
    stages = parser.add_mutually_exclusive_group()
    stages.add_argument('--stage', choices=('selection-fixture', 'archive-fixture', 'backup-fixture', 'compute-lifecycle', 'unified-files', 'scoped-contracts', 'active-bot-status', 'title-confirmation-contract', 'title-confirmation', 'durable-progress', 'file-first', 'chat-consolidation', 'employee'), help='strict scoped acceptance stage')
    parser.add_argument('--employee-phase', choices=EMPLOYEE_PHASES, help='required for employee only')
    parser.add_argument('--phase', choices=CONSOLIDATION_PHASES, help='required for chat-consolidation only')
    stages.add_argument('--skills-stage', choices=('all', 'recovery', 'postgres'), help='strict skills acceptance (separate from full Bot release)')
    stages.add_argument('--agent-stage', choices=('execution', 'progress', 'learning', 'continuity', 'postgres', 'all'), help='strict agent acceptance (separate from full Bot release)')
    parser.add_argument('--config', type=Path, help='explicit isolated skills or agent launcher configuration')
    parser.add_argument('--case', choices=('service-protocol', 'bot-storage', 'session-compatibility', 'compute-controller', 'native-drill'), help='exact unified-files acceptance case')
    parser.add_argument('--backend', choices=('docker', 'k8s', 'all'), help='explicit backend for scoped-contracts or unified-files')
    parser.add_argument('--report', type=Path, help='scoped acceptance machine-readable evidence output')
    parser.add_argument('--soak', action='store_true', help='request optional two-hour wall-clock tier (blocks until implemented)')
    parser.add_argument('--real-provider', action='store_true', help='request optional paid-provider tier (blocks until implemented)')
    parser.add_argument('--postgres', action='store_true', help='request dedicated durable-progress PostgreSQL tier')
    parser.add_argument('--defer-kubernetes-postgresql', action='store_true',
                        help='user-requested local profile: report live Kubernetes/PostgreSQL DEFERRED, never PASS; only file-first/chat-consolidation')
    parser.add_argument('--checks-only', action='store_true', help='active-bot-status driver self-checks only; NOT behavior acceptance')
    args = parser.parse_args(argv)
    if args.stage == 'selection-fixture':
        if (args.backend or args.case or args.employee_phase or args.phase or args.preflight
                or args.local_only or args.config or args.soak or args.real_provider
                or args.postgres or args.defer_kubernetes_postgresql or args.checks_only):
            parser.error('selection-fixture is a fixed Linux leaf; only --report is accepted')
        return selection_fixture(args)
    if args.stage == 'archive-fixture':
        if (args.backend or args.case or args.employee_phase or args.phase or args.preflight
                or args.local_only or args.config or args.soak or args.real_provider
                or args.postgres or args.defer_kubernetes_postgresql or args.checks_only):
            parser.error('archive-fixture is a fixed Linux leaf; only --report is accepted')
        return archive_fixture(args)
    if args.stage == 'backup-fixture':
        if (args.backend or args.case or args.employee_phase or args.phase or args.preflight
                or args.local_only or args.config or args.soak or args.real_provider
                or args.postgres or args.defer_kubernetes_postgresql or args.checks_only):
            parser.error('backup-fixture is a fixed Linux leaf; only --report is accepted')
        return backup_fixture(args)
    if args.stage == 'compute-lifecycle':
        if (not args.backend or args.case not in (None, 'compute-controller') or args.employee_phase or args.phase
                or args.preflight or args.local_only or args.config or args.soak or args.real_provider
                or args.postgres or args.defer_kubernetes_postgresql or args.checks_only):
            parser.error('compute-lifecycle requires --backend docker|k8s|all; no partial acceptance flags')
        if args.backend != 'docker':
            return unified_backend_aggregate(args)
        args.case = args.case or 'compute-lifecycle'
        return unified_files_service_protocol(args)
    if args.stage == 'unified-files':
        if (args.backend not in (None, 'docker', 'k8s', 'all') or args.case not in (None, 'native-drill') + UNIFIED_FILES_CASES or args.employee_phase or args.phase or args.preflight
                or args.local_only or args.config or args.soak or args.real_provider or args.postgres
                or args.defer_kubernetes_postgresql or args.checks_only):
            parser.error('unified-files accepts --backend docker|k8s|all and optional --case service-protocol|bot-storage|session-compatibility; no partial evidence')
        args.backend = args.backend or 'docker'
        if args.case == 'native-drill':
            return unified_backend_aggregate(args)
        if args.backend == 'docker' and args.case:
            return unified_files_service_protocol(args)
        return unified_backend_aggregate(args)
    if args.case:
        parser.error('--case requires --stage unified-files')
    if args.stage == 'scoped-contracts':
        if (args.backend != 'docker' or args.employee_phase or args.phase or args.preflight
                or args.local_only or args.config or args.soak or args.real_provider
                or args.postgres or args.defer_kubernetes_postgresql or args.checks_only):
            parser.error('scoped-contracts requires --backend docker and forbids partial/config/provider/deployment flags')
        return scoped_contracts(args)
    if args.backend:
        parser.error('--backend requires --stage scoped-contracts')
    if args.stage == 'active-bot-status':
        if args.employee_phase or args.phase or args.preflight or args.local_only or args.config or args.soak or args.real_provider or args.postgres or args.defer_kubernetes_postgresql:
            parser.error('active-bot-status forbids partial/config/provider/deployment flags')
        return active_bot_status(args)
    if args.checks_only:
        parser.error('--checks-only requires --stage active-bot-status')
    if args.stage == 'employee':
        if not args.employee_phase or args.phase or args.preflight or args.local_only or args.config or args.soak or args.real_provider or args.postgres or args.defer_kubernetes_postgresql:
            parser.error('employee requires --employee-phase and forbids partial/config/provider/deployment flags')
        return employee(args)
    if args.employee_phase:
        parser.error('--employee-phase requires --stage employee')
    if args.defer_kubernetes_postgresql and args.stage not in ('chat-consolidation', 'file-first'):
        parser.error('--defer-kubernetes-postgresql requires --stage chat-consolidation or file-first')
    if args.stage == 'chat-consolidation':
        if not args.phase or args.preflight or args.local_only or args.config or args.soak or args.real_provider or args.postgres:
            parser.error('chat-consolidation requires --phase and forbids partial/config/provider flags')
        return chat_consolidation(args)
    if args.phase:
        parser.error('--phase requires --stage chat-consolidation')
    if args.stage == 'file-first':
        if args.preflight or args.local_only or args.config or args.soak or args.real_provider or args.postgres:
            parser.error('file-first requires all tiers and forbids partial/config/provider flags')
        return file_first(args)
    if args.stage == 'durable-progress':
        if args.preflight or args.local_only or (args.config and not (args.soak or args.real_provider)):
            parser.error('durable-progress forbids partial modes; --config requires optional soak/provider tier')
        return durable_progress(args)
    if args.report or args.soak or args.real_provider or args.postgres:
        parser.error('--report/--soak/--real-provider/--postgres require --stage durable-progress')
    if args.stage:
        if args.preflight or args.local_only or args.config:
            parser.error('--stage forbids --preflight, --local-only and --config')
        if args.stage == 'title-confirmation':
            return title_confirmation()
        return title_confirmation_contract()
    if args.agent_stage:
        if args.preflight or args.local_only:
            parser.error('--agent-stage forbids --preflight and --local-only')
        from employee_http_acceptance import main as agent_main
        return agent_main(['--agent-stage', args.agent_stage] + (['--config', str(args.config)] if args.config else []))
    if args.skills_stage:
        if args.preflight or args.local_only:
            parser.error('--skills-stage forbids --preflight and --local-only')
        from skills_acceptance_driver import main as skills_main
        return skills_main(['--skills-stage', args.skills_stage] + (['--config', str(args.config)] if args.config else []))
    if args.config:
        parser.error('--config requires --skills-stage all')
    env = clean_env(os.environ)
    statuses = {gate: "NOT RUN" for gate in GATES}
    outcome = "NOT RELEASE READY"
    try:
        errors = prerequisites(env, args.local_only)
        if errors:
            for error in errors:
                print("BLOCKED: " + error)
            return 2
        # Read-only infrastructure probes, never create namespaces/pull images.
        if not args.local_only:
            current = subprocess.run(["kubectl", "config", "current-context"], env=env, capture_output=True, text=True, timeout=20)
            if current.returncode or current.stdout.strip() != env["ASTONISH_BOTS_K8S_CONTEXT"]:
                print("BLOCKED: kubectl current-context must match ASTONISH_BOTS_K8S_CONTEXT; driver never changes contexts")
                return 2
            probes = [["docker", "info", "--format", "{{.ServerVersion}}"],
                      ["docker", "image", "inspect", "--format", "{{.Id}}", IMAGE],
                      ["kubectl", "--context", env["ASTONISH_BOTS_K8S_CONTEXT"], "--request-timeout=15s",
                       "get", "namespace", env["ASTONISH_E2E_SANDBOX_NAMESPACE"]]]
            for probe in probes:
                if not run(probe, env, timeout=30):
                    print("BLOCKED: infrastructure probe failed")
                    return 2
        if args.preflight:
            print("PREREQUISITES CHECKED ONLY; no acceptance tests executed")
            return 0
        # No live/integration flag inherited by make test; opt-in tests have dedicated strict gates below.
        # Local gates must not initialize deployment clients from inherited cluster settings.
        # Keep env intact: prerequisites and the live Kubernetes gate require that config.
        deployment_keys = {"ASTONISH_PG_ACTIVATION_DISPOSABLE", "ASTONISH_TEST_DSN", "KUBECONFIG", "ASTONISH_BOTS_K8S_CONTEXT",
                           "ASTONISH_BOTS_K8S_ISOLATED", "ASTONISH_E2E_SANDBOX_NAMESPACE",
                           "ASTONISH_E2E_CONTROL_PLANE_NAMESPACE", "ASTONISH_E2E_DEDICATED",
                           "ASTONISH_E2E_HOMES_PVC"}
        unit_env = {k: v for k, v in env.items() if k not in deployment_keys}
        with tempfile.TemporaryDirectory(prefix="astonish-bots-acceptance-") as temporary:
            makefile = Path(temporary) / "Makefile"
            makefile.write_text(sanitized_makefile((ROOT / "Makefile").read_text()))
            commands = [
                ("make-test", ["make", "-f", str(makefile), "test"], unit_env, None),
                ("frontend-typecheck", ["npm", "--prefix", "web", "run", "typecheck"], unit_env, None),
                ("frontend-build", ["npm", "--prefix", "web", "run", "build"], unit_env, None),
                ("frontend-lint", ["npm", "--prefix", "web", "run", "lint"], unit_env, None),
                ("make-lint", ["make", "-f", str(makefile), "lint"], unit_env, None),
            ]
            browser_env = dict(unit_env, ASTONISH_BOT_BROWSER_ACCEPTANCE="1", ASTONISH_MEMORY_BROWSER_ACCEPTANCE="1",
                               ASTONISH_STREAM_BROWSER_ACCEPTANCE="1", ASTONISH_MEMORY_BROWSER_PATH=env["ASTONISH_BOT_BROWSER_PATH"],
                               ASTONISH_STREAM_BROWSER_PATH=env["ASTONISH_BOT_BROWSER_PATH"])
            commands += [("browser", go_command("./pkg/api", BROWSER, pattern="^(" + "|".join(BROWSER) + "|TestChatChronologyHTTPAcceptance_.*|TestMemoryHTTPAcceptance_.*)$"), browser_env, GoEvidence(BROWSER)),
                         ("daemon-http", go_command("./pkg/daemon", DAEMON_HTTP), unit_env, GoEvidence(DAEMON_HTTP)),
                         ("cli-pty", go_command("./cmd/astonish", CLI), unit_env, GoEvidence(CLI)),
                         ("sqlite", go_command("./pkg/store/entstore", ["TestBotHomeBindingPersistence", "TestBotScheduledTickSQLite"], pattern="^Test.*Bot"), unit_env, GoEvidence(["TestBotHomeBindingPersistence", "TestBotScheduledTickSQLite"]))]
            if not args.local_only:
                commands += [("postgres", go_command("./pkg/store/entstore", PG, "integration"), env, GoEvidence(PG)),
                             ("docker-home", go_command("./pkg/sandbox/docker", ["TestBotHomeDockerPersistenceLive"]), dict(env, ASTONISH_TEST_DOCKER="1"), GoEvidence(["TestBotHomeDockerPersistenceLive"])),
                             ("kubernetes-home", go_command("./tests/e2e/bots", LIVE_BOTS, "e2e"), dict(env, ASTONISH_E2E_SANDBOX_BACKEND="k8s"), GoEvidence(LIVE_BOTS))]
            successful_evidence = []
            for name, command, child_env, evidence in commands:
                statuses[name] = "RUNNING"
                try:
                    statuses[name] = "PASS" if run(command, child_env, evidence) else "FAIL"
                except (OSError, TimeoutError) as error:
                    statuses[name] = "FAIL"
                    print("ERROR " + redact(str(error), env))
                if statuses[name] == "PASS" and evidence is not None:
                    successful_evidence.append(evidence)
                # Continue independent gates: lint failure is visible, never suppressed.
            coverage_errors = scenario_coverage_errors(successful_evidence)
            statuses["spec-coverage"] = "FAIL" if coverage_errors else "PASS"
            if coverage_errors:
                print("GATE FAILED: full lifecycle acceptance not implemented/evidenced")
                for error in coverage_errors:
                    print("COVERAGE FAILURE " + redact(error, env))
            # Local collection remains useful and retains its documented exit 3;
            # this is NOT a waiver: the full release gate still explicitly fails.
            if any(value == "FAIL" for name, value in statuses.items() if name != "spec-coverage"):
                return 1
            if args.local_only:
                outcome = "PARTIAL LOCAL EVIDENCE ONLY — NOT RELEASE READY"
                return 3
            if all(value == "PASS" for value in statuses.values()):
                outcome = "FULL BOT RELEASE ACCEPTANCE PASSED (OpenShell explicitly deferred)"
                return 0
            return 1
    except (KeyboardInterrupt, OSError, TimeoutError) as error:
        print("ABORTED " + redact(str(error), env))
        return 1
    finally:
        print("\nBOT ACCEPTANCE SUMMARY")
        for name, status in statuses.items():
            print(name + ": " + status)
        print("OpenShell: DEFERRED (not a release gate)")
        print(outcome, flush=True)


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, lambda *_: (_ for _ in ()).throw(KeyboardInterrupt()))
    sys.exit(main())
