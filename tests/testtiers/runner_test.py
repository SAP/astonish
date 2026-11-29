"""Fail-closed fixtures; no Go test bodies are run by these unit tests."""
import argparse
import contextlib
import copy
import io
import json
import re
from pathlib import Path
import signal
import subprocess
import tempfile
import threading
import unittest
from unittest import mock

import runner


# These are real ordinary-discovery roots, not placeholder fixture names. None
# requires external infrastructure; their passing terminal events prove execution.
FAST_SENTINELS = {
    './pkg/api': (
        'TestBotConversationalControlHTTPAcceptance',
        'TestScopedChatRuntimeParserWrapper',
        'TestIsolatedBotWorkflowEvidence',
        'TestInternalIsolatedBotWorkflowEvidence',
    ),
    './pkg/daemon': (
        'TestBotConfiguredProtocolPolicyBoundaries',
        'TestIsolatedBotWorkflowEvidence',
        'TestBotIntentLiveGuardNeverElevatesConversation',
    ),
    './pkg/store/entstore': (
        'TestBotContentVersionCodec',
        'TestBotContentVersionCodecMissingStorage',
    ),
    './pkg/browser': ('TestNavigationGuardAllowLoopbackRetainsSSRFProtection',),
}


def assert_fast_report(report, entries, coverage):
    """Validate a real, full fast-tier report without running Go test bodies."""
    check = unittest.TestCase()
    check.assertEqual(report['schema_version'], 1)
    check.assertEqual(report['tier'], 'fast')
    check.assertIs(report['success'], True)
    check.assertIs(report['list_only'], False)
    check.assertEqual(report['errors'], [])
    check.assertEqual(len(entries), 105)
    discovered = report['discovered_packages']
    expected = runner.build_selection(discovered, entries, 'fast', count=report['count'])
    check.assertEqual(report['selected_roots'], expected['selected_roots'])
    check.assertEqual(report['excluded_roots'], expected['excluded_roots'])
    check.assertEqual(set(report['packages']), set(report['selected_roots']))
    for p, result in report['packages'].items():
        # Go reports packages with no test files as skip, not pass. This is
        # acceptable only when ordinary discovery confirms that identity.
        status = 'pass' if discovered[p]['has_test_files'] else 'skip'
        check.assertEqual(result['status'], status, p)
    for command in report['commands']:
        check.assertEqual(command['exit_code'], 0)
        check.assertEqual(command['errors'], [])
    controlled = {(e['package'], e['test']) for e in entries}
    passed = {}
    for observed in report['observed_tests']:
        p, name = observed['package'], observed['test']
        root = name.split('/', 1)[0]
        check.assertNotIn((p, root), controlled, f'controlled root/descendant executed: {p}:{name}')
        check.assertIn(root, report['selected_roots'][p])
        check.assertNotEqual(observed['status'], 'fail', f'{p}:{name}')
        if name == root and observed['status'] == 'pass':
            passed[(p, root)] = passed.get((p, root), 0) + 1
    for p, names in FAST_SENTINELS.items():
        for name in names:
            check.assertIn(name, discovered[p]['tests'], f'undiscovered sentinel: {p}:{name}')
            check.assertEqual(passed.get((p, name), 0), report['count'], f'fast sentinel did not pass: {p}:{name}')
    coverage = Path(coverage).resolve()
    check.assertEqual(report['coverage_path'], str(coverage))
    # Reuse the strict atomic profile parser, without overwriting the evidence.
    with tempfile.TemporaryDirectory() as tmp:
        runner.merge_coverage([(coverage, False)], Path(tmp) / 'validated.cover')
    lines = coverage.read_text().splitlines()
    check.assertGreater(len(lines), 1, 'coverage contains no statement blocks')
    check.assertTrue(any(int(line.rsplit(' ', 1)[1]) > 0 for line in lines[1:]),
                     'coverage contains no executed statements')


def assert_controlled_listing(report, entries):
    """Prove all 105 excluded roots remain selectable after real discovery."""
    check = unittest.TestCase()
    check.assertEqual(len(entries), 105)
    check.assertEqual(report['tier'], 'controlled')
    check.assertIs(report['success'], True)
    check.assertIs(report['list_only'], True)
    check.assertEqual(report['errors'], [])
    expected = runner.build_selection(report['discovered_packages'], entries, 'controlled')
    check.assertEqual(report['selected_roots'], expected['selected_roots'])
    check.assertEqual(sum(map(len, report['selected_roots'].values())), 105)
    check.assertEqual(report['observed_tests'], [])


def entry(package='./pkg/a', name='TestControlled'):
    return {'package': package, 'test': name, 'source': package[2:] + '/journey_test.go',
            'rationale': 'Composed controlled runtime journey.'}


def package(name, tests=(), files=True):
    return {'import_path': 'example.test/repo/' + name[2:], 'tests': list(tests), 'has_test_files': files}


def event(identity, action, name=None, **extra):
    value = {'Package': identity, 'Action': action}
    if name is not None:
        value['Test'] = name
    value.update(extra)
    return json.dumps(value) + '\n'


class FakeProcess:
    def __init__(self, output, code=0):
        self.stdout = io.StringIO(output)
        self.code = code
        self.returncode = None
        self.pid = 87654321
        self.terminated = False

    def wait(self, timeout=None):
        self.returncode = self.code
        return self.code

    def poll(self):
        return self.returncode

    def terminate(self):
        self.terminated = True
        self.code = -15
        self.returncode = -15

    def kill(self):
        self.terminate()


class TierSelectorTests(unittest.TestCase):
    def setUp(self):
        self.entries = [entry()]
        self.packages = {'./pkg/a': package('./pkg/a', ['TestControlled', 'TestGuard']),
                         './pkg/b': package('./pkg/b', ['TestCodec', 'TestControlled']),
                         './pkg/empty': package('./pkg/empty', [], False)}

    def selection(self, tier='fast', **kwargs):
        return runner.build_selection(self.packages, self.entries, tier, **kwargs)

    def test_fast_and_controlled_partition(self):
        fast, controlled = self.selection(), self.selection('controlled')
        for p, info in self.packages.items():
            f = set(fast['selected_roots'].get(p, []))
            c = set(controlled['selected_roots'].get(p, []))
            self.assertFalse(f & c)
            self.assertEqual(f | c, set(info['tests']))
        self.assertEqual(len(fast['commands']), 2)
        self.assertNotIn('-skip', fast['commands'][1]['argv'])
        self.assertIn('-skip', fast['commands'][0]['argv'])

    def test_package_qualified_name_collision(self):
        fast = self.selection()
        self.assertNotIn('TestControlled', fast['selected_roots']['./pkg/a'])
        self.assertIn('TestControlled', fast['selected_roots']['./pkg/b'])
        self.assertEqual(self.selection('controlled')['selected_roots'], {'./pkg/a': ['TestControlled']})

    def test_initial_105_manifest_and_fast_sentinels(self):
        entries = runner.load_manifest()
        self.assertEqual(len(entries), 105)
        counts = {}
        packages = {}
        for e in entries:
            counts[e['package']] = counts.get(e['package'], 0) + 1
            packages.setdefault(e['package'], package(e['package']))['tests'].append(e['test'])
            self.assertTrue((runner.ROOT / e['source']).is_file())
        self.assertEqual(counts, {'./pkg/api': 57, './pkg/daemon': 37, './pkg/launcher': 8, './pkg/store/entstore': 3})
        sentinels = FAST_SENTINELS
        for p, names in sentinels.items():
            packages.setdefault(p, package(p))['tests'].extend(names)
        fast = runner.build_selection(packages, entries, 'fast')
        for p, names in sentinels.items():
            self.assertTrue(set(names) <= set(fast['selected_roots'][p]))
        self.assertNotIn('TestBotConversationalControlHTTPAcceptance', fast['selected_roots']['./pkg/launcher'])
        self.assertEqual(sum(map(len, runner.build_selection(packages, entries, 'controlled')['selected_roots'].values())), 105)

    def load_data(self, data):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / 'manifest.json'
            path.write_text(json.dumps(data))
            return runner.load_manifest(path)

    def test_manifest_rejects_invalid_version_empty_duplicates_identifiers_source(self):
        base = {'schema_version': 1, 'controlled': self.entries}
        mutations = [None, {}, dict(base, schema_version=2), dict(base, schema_version=True),
                     dict(base, controlled=[]), dict(base, controlled=self.entries * 2)]
        for field, value in [('test', 'TestControlled/sub'), ('test', 'Test$Oops'), ('package', './pkg/../bad'),
                             ('rationale', ''), ('source', '/tmp/x_test.go'), ('source', 'pkg/b/x_test.go')]:
            data = copy.deepcopy(base)
            data['controlled'][0][field] = value
            mutations.append(data)
        for value in mutations:
            with self.subTest(value=value), self.assertRaises(runner.TierError):
                self.load_data(value)

    def test_stale_unknown_bad_regex_and_empty_selection(self):
        with self.assertRaisesRegex(runner.TierError, 'stale'):
            runner.build_selection(self.packages, [entry(name='TestAbsent')], 'fast')
        for kwargs in ({'package': './pkg/missing'}, {'run': '['}, {'run': '^Missing$'},
                       {'count': 0}, {'count': -1}, {'count': True}):
            with self.subTest(kwargs=kwargs), self.assertRaises(runner.TierError):
                self.selection(**kwargs)
        with self.assertRaisesRegex(runner.TierError, 'empty'):
            self.selection('controlled', package='./pkg/b')
        with self.assertRaisesRegex(runner.TierError, 'empty'):
            self.selection(package='./pkg/empty')

    def test_count_and_run_narrow_and_forward_exact_selectors(self):
        report = self.selection(run='Controlled|Guard', count=3)
        self.assertEqual(report['selected_roots']['./pkg/a'], ['TestGuard'])
        argv = report['commands'][0]['argv']
        self.assertIn('-count=3', argv)
        self.assertEqual(argv[argv.index('-run') + 1], '^(TestGuard)$')
        controlled = self.selection('controlled', run='^TestControlled$', count=2)
        self.assertIn('-count=2', controlled['commands'][0]['argv'])
        self.assertEqual(controlled['selected_roots'], {'./pkg/a': ['TestControlled']})
        for value in ['0', '-2', 'x']:
            with self.assertRaises(argparse.ArgumentTypeError):
                runner.positive_count(value)
        self.assertEqual(runner.positive_count('4'), 4)

    def evidence(self, tier='fast', **kwargs):
        report = self.selection(tier, package='./pkg/a', **kwargs)
        return runner.Evidence(report['commands'][0], report, self.packages)

    def test_excluded_runtime_event_fails(self):
        identity = self.packages['./pkg/a']['import_path']
        for name in ('TestControlled', 'TestControlled/child/grandchild'):
            with self.subTest(name=name), self.assertRaisesRegex(runner.TierError, 'excluded'):
                self.evidence().feed(event(identity, 'run', name))
        ev = runner.Evidence(self.selection()['commands'][1], self.selection(), self.packages)
        ev.feed(event(self.packages['./pkg/b']['import_path'], 'run', 'TestControlled'))

    def test_controlled_missing_or_skipped_root_fails(self):
        identity = self.packages['./pkg/a']['import_path']
        for status in (None, 'skip', 'fail'):
            ev = self.evidence('controlled')
            if status:
                ev.feed(event(identity, 'run', 'TestControlled'))
                ev.feed(event(identity, status, 'TestControlled'))
            ev.feed(event(identity, 'pass'))
            with self.subTest(status=status), self.assertRaises(runner.TierError):
                ev.validate(0)
        ev = self.evidence('controlled', count=2)
        for _ in range(2):
            ev.feed(event(identity, 'run', 'TestControlled'))
            ev.feed(event(identity, 'pass', 'TestControlled', Elapsed=.1))
        ev.feed(event(identity, 'pass', Elapsed=.5))
        ev.validate(0)
        self.assertEqual(len(ev.tests), 2)

    def test_malformed_missing_completion_failed_and_canceled_commands(self):
        identity = self.packages['./pkg/a']['import_path']
        for output in ('not-json\n', '{}\n', event(identity, 'run', 'TestGuard'),
                       event(identity, 'output', Output='[no tests to run]\n'),
                       event(identity, 'pass')):
            process = FakeProcess(output)
            with contextlib.redirect_stdout(io.StringIO()), mock.patch.object(runner.ProcessRegistry, 'terminate', lambda self, p: p.terminate()):
                report = self.selection(package='./pkg/a')
                result = runner.execute_command(report['commands'][0], report, self.packages, runner.ROOT,
                                                runner.ProcessRegistry(), popen=lambda *a, **k: process)
            self.assertTrue(result['errors'])
        for code in (1, -signal.SIGTERM):
            ev = self.evidence()
            ev.feed(event(identity, 'run', 'TestGuard'))
            ev.feed(event(identity, 'pass', 'TestGuard'))
            ev.feed(event(identity, 'pass'))
            with self.assertRaisesRegex(runner.TierError, 'failed/canceled'):
                ev.validate(code)

    def test_no_test_packages_allowed_only_from_discovery(self):
        report = self.selection()
        command = {'argv': [], 'packages': ['./pkg/empty']}
        ev = runner.Evidence(command, report, self.packages)
        ev.feed(event(self.packages['./pkg/empty']['import_path'], 'skip', Output='[no test files]'))
        ev.validate(0)
        ev = self.evidence()
        ev.feed(event(self.packages['./pkg/a']['import_path'], 'skip'))
        with self.assertRaises(runner.TierError):
            ev.validate(0)

    def test_event_schema_unknown_package_duplicate_completion(self):
        for line in ('[]', '{"Action":"surprise","Package":"p"}', event('p', 'pass', Elapsed=-1),
                     event('p', 'run', Test=[])):
            with self.subTest(line=line), self.assertRaises(runner.TierError):
                runner.decode_event(line)
        with self.assertRaises(runner.TierError):
            self.evidence().feed(event('unknown', 'pass'))
        ev = self.evidence()
        identity = self.packages['./pkg/a']['import_path']
        ev.feed(event(identity, 'pass'))
        with self.assertRaises(runner.TierError):
            ev.feed(event(identity, 'pass'))

    def test_discovery_grouped_argv_no_bodies_and_no_test_identity(self):
        calls = []
        listing = [{'Dir': str(runner.ROOT / p[2:]), 'ImportPath': info['import_path'],
                    'TestGoFiles': ['fixture_test.go'] if info['has_test_files'] else []}
                   for p, info in self.packages.items()]
        output = ''.join(event(info['import_path'], 'output', Output='\n'.join(info['tests']) + '\n') +
                         event(info['import_path'], 'pass' if info['has_test_files'] else 'skip')
                         for info in self.packages.values())
        def capture(argv, root):
            calls.append(argv)
            return ''.join(json.dumps(v) + '\n' for v in listing) if argv[1] == 'list' else output
        self.assertEqual(runner.discover(capture=capture), self.packages)
        self.assertEqual(len(calls), 2)
        self.assertEqual(calls[0], ['go', 'list', '-json', './...'])
        self.assertEqual(calls[1][:5], ['go', 'test', '-json', '-list', '^Test'])
        for suffix in ('garbage\n', event(listing[0]['ImportPath'], 'run', 'TestGuard')):
            with self.assertRaises(runner.TierError):
                runner.discover(capture=lambda argv, root: ''.join(json.dumps(v) for v in listing) if argv[1] == 'list' else suffix)
        with self.assertRaisesRegex(runner.TierError, 'missing'):
            runner.discover(capture=lambda argv, root: ''.join(json.dumps(v) for v in listing) if argv[1] == 'list' else '')

    def test_capture_subprocess_argv_and_failures(self):
        with mock.patch.object(runner.subprocess, 'run', return_value=subprocess.CompletedProcess([], 0, 'ok', '')) as call:
            self.assertEqual(runner.checked_capture(['go', 'list', './...'], runner.ROOT), 'ok')
            self.assertNotIn('shell', call.call_args.kwargs)
            self.assertEqual(call.call_args.args[0], ['go', 'list', './...'])
        with mock.patch.object(runner.subprocess, 'run', return_value=subprocess.CompletedProcess([], 1, '', 'bad')):
            with self.assertRaises(runner.TierError):
                runner.checked_capture(['go', 'list'], runner.ROOT)

    def test_list_reports_without_execution_and_invalid_count(self):
        with mock.patch.object(runner, 'load_manifest', return_value=self.entries), mock.patch.object(runner, 'discover', return_value=self.packages), mock.patch.object(runner, 'execute') as execute:
            with contextlib.redirect_stdout(io.StringIO()) as output:
                self.assertEqual(runner.main(['controlled', '--list']), 0)
            report = json.loads(output.getvalue())
            self.assertTrue(report['list_only'])
            self.assertEqual(report['selected_roots'], {'./pkg/a': ['TestControlled']})
            execute.assert_not_called()
        with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
            runner.main(['fast', '--count', '0'])

    def test_canceled_registry_prevents_start(self):
        registry = runner.ProcessRegistry()
        registry.cancel()
        report = self.selection(package='./pkg/a')
        popen = mock.Mock()
        result = runner.execute_command(report['commands'][0], report, self.packages, runner.ROOT, registry, popen)
        self.assertIn('canceled', result['errors'][0])
        popen.assert_not_called()

    def test_registry_terminates_process_group_and_escalates(self):
        process = FakeProcess('')
        with mock.patch.object(runner.os, 'killpg') as killpg:
            runner.ProcessRegistry().terminate(process)
            killpg.assert_called_once_with(process.pid, signal.SIGTERM)
        process = FakeProcess('')
        with mock.patch.object(process, 'wait', side_effect=[subprocess.TimeoutExpired('go', 3), -9]), mock.patch.object(runner.os, 'killpg') as killpg:
            runner.ProcessRegistry().terminate(process)
            self.assertEqual([call.args[1] for call in killpg.call_args_list], [signal.SIGTERM, signal.SIGKILL])

    def test_coverage_merge_preserves_blocks(self):
        with tempfile.TemporaryDirectory() as tmp:
            a, b, out = [Path(tmp) / name for name in ('a', 'b', 'out')]
            a.write_text('mode: atomic\nz.go:2.1,3.2 2 4\na.go:1.1,1.3 1 0\n')
            b.write_text('mode: atomic\nz.go:2.1,3.2 2 6\nb.go:1.1,2.3 3 2\n')
            runner.merge_coverage([(a, False), (b, False)], out)
            self.assertEqual(out.read_text(), 'mode: atomic\na.go:1.1,1.3 1 0\nb.go:1.1,2.3 3 2\nz.go:2.1,3.2 2 10\n')

    def test_coverage_mismatch_malformed_missing_and_atomic_preservation(self):
        with tempfile.TemporaryDirectory() as tmp:
            a, b, out = [Path(tmp) / name for name in ('a', 'b', 'out')]
            a.write_text('mode: atomic\na.go:1.1,1.2 1 1\n')
            out.write_text('previous valid output')
            for content in ('mode: count\n', '', 'mode: atomic\ninvalid\n',
                            'mode: atomic\na.go:1.1,1.2 2 4\n',
                            'mode: atomic\na.go:0.1,1.2 1 4\n',
                            'mode: atomic\na.go:1.1,1.2 1 -1\n',
                            'mode: atomic\na.go:1.1,1.2 1 4\na.go:1.1,1.2 1 4\n'):
                b.write_text(content)
                with self.subTest(content=content), self.assertRaises(runner.TierError):
                    runner.merge_coverage([(a, False), (b, False)], out)
                self.assertEqual(out.read_text(), 'previous valid output')
            b.unlink()
            with self.assertRaisesRegex(runner.TierError, 'missing'):
                runner.merge_coverage([(b, False)], out)
            runner.merge_coverage([(b, True)], out)
            self.assertEqual(out.read_text(), 'mode: atomic\n')

    def test_execute_interruption_records_failure_and_cleans_children(self):
        report = self.selection(package='./pkg/a')
        future = mock.Mock()
        future.result.side_effect = [KeyboardInterrupt(), {'exit_code': -15, 'errors': ['canceled'], 'packages': {}, 'tests': []}]
        pool = mock.Mock()
        pool.submit.return_value = future
        with mock.patch.object(runner.concurrent.futures, 'ThreadPoolExecutor', return_value=pool), mock.patch.object(runner.ProcessRegistry, 'cancel') as cancel:
            self.assertFalse(runner.execute(report, self.packages))
            cancel.assert_called_once()
        self.assertIn('interrupted', report['errors'][0])
        self.assertEqual(report['commands'][0]['exit_code'], -15)
        pool.shutdown.assert_called_once_with(wait=True, cancel_futures=True)

    def test_failure_report_does_not_claim_success(self):
        with tempfile.TemporaryDirectory() as tmp, mock.patch.object(runner, 'load_manifest', side_effect=runner.TierError('stale fixture')), contextlib.redirect_stderr(io.StringIO()):
            report = Path(tmp) / 'report.json'
            self.assertEqual(runner.main(['fast', '--report', str(report)]), 1)
            data = json.loads(report.read_text())
            self.assertFalse(data['success'])
            self.assertIn('stale fixture', data['errors'])

    def test_execute_at_most_two_groups_coverage_and_cleanup(self):
        report = self.selection()
        gate, lock = threading.Event(), threading.Lock()
        active = [0, 0]
        temporary_paths = []
        def fake_command(command, report, packages, root, registry):
            with lock:
                active[0] += 1
                active[1] = max(active)
                if active[0] == 2:
                    gate.set()
            self.assertTrue(gate.wait(3))
            coverage_arg = next(v for v in command['argv'] if v.startswith('-coverprofile='))
            profile = Path(coverage_arg.split('=', 1)[1])
            temporary_paths.append(profile)
            profile.write_text('mode: atomic\na.go:1.1,1.2 1 1\n')
            with lock:
                active[0] -= 1
            return {'exit_code': 0, 'errors': [], 'packages': {p: {'status': 'pass'} for p in command['packages']}, 'tests': []}
        with tempfile.TemporaryDirectory() as tmp, mock.patch.object(runner, 'execute_command', side_effect=fake_command):
            coverage = Path(tmp) / 'merged'
            self.assertTrue(runner.execute(report, self.packages, coverage=coverage))
            self.assertEqual(active[1], 2)
            self.assertIn('1 2', coverage.read_text())
            self.assertEqual(report['coverage_path'], str(coverage.resolve()))
            self.assertGreaterEqual(report['wall_seconds'], 0)
        self.assertTrue(all(not p.exists() for p in temporary_paths))


class ReportAcceptanceTests(unittest.TestCase):
    def setUp(self):
        self.entries = runner.load_manifest()
        self.packages = {}
        for e in self.entries:
            self.packages.setdefault(e['package'], package(e['package']))['tests'].append(e['test'])
        for p, names in FAST_SENTINELS.items():
            self.packages.setdefault(p, package(p))['tests'].extend(names)
        self.packages['./pkg/no_tests'] = package('./pkg/no_tests', files=False)
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.coverage = Path(self.temporary.name) / 'fast.cover'
        self.coverage.write_text('mode: atomic\na.go:1.1,2.2 1 1\n')
        self.report = runner.build_selection(self.packages, self.entries, 'fast')
        self.report.update(success=True, list_only=False, coverage_path=str(self.coverage.resolve()))
        self.report['packages'] = {p: {'status': 'pass' if info['has_test_files'] else 'skip'}
                                   for p, info in self.packages.items()}
        self.report['observed_tests'] = [
            {'package': p, 'test': name, 'status': 'pass', 'elapsed': .01}
            for p, names in FAST_SENTINELS.items() for name in names]
        for command in self.report['commands']:
            command.update(exit_code=0, errors=[])

    def test_complete_fast_report_accepts_real_named_sentinels_and_coverage(self):
        assert_fast_report(self.report, self.entries, self.coverage)

    def test_report_rejects_controlled_roots_and_nested_descendants(self):
        e = self.entries[0]
        for suffix in ('', '/child/grandchild'):
            report = copy.deepcopy(self.report)
            report['observed_tests'].append({'package': e['package'], 'test': e['test'] + suffix, 'status': 'pass'})
            with self.subTest(suffix=suffix), self.assertRaisesRegex(AssertionError, 'controlled root/descendant'):
                assert_fast_report(report, self.entries, self.coverage)

    def test_report_rejects_missing_skipped_and_failed_sentinels(self):
        for status in (None, 'skip', 'fail'):
            report = copy.deepcopy(self.report)
            if status is None:
                report['observed_tests'].pop(0)
            else:
                report['observed_tests'][0]['status'] = status
            with self.subTest(status=status), self.assertRaises(AssertionError):
                assert_fast_report(report, self.entries, self.coverage)

    def test_report_rejects_failed_missing_packages_commands_and_list_only(self):
        for mutation in ('failed-package', 'missing-package', 'failed-command', 'list-only', 'errors', 'selection'):
            report = copy.deepcopy(self.report)
            if mutation == 'failed-package':
                report['packages']['./pkg/api']['status'] = 'fail'
            elif mutation == 'missing-package':
                del report['packages']['./pkg/api']
            elif mutation == 'failed-command':
                report['commands'][0]['exit_code'] = 1
            elif mutation == 'list-only':
                report['list_only'] = True
            elif mutation == 'errors':
                report['errors'].append('incomplete execution')
            else:
                report['selected_roots']['./pkg/api'].pop()
            with self.subTest(mutation=mutation), self.assertRaises(AssertionError):
                assert_fast_report(report, self.entries, self.coverage)

    def test_report_rejects_invalid_empty_unexecuted_or_missing_coverage(self):
        for content in ('mode: count\na.go:1.1,2.2 1 1\n', 'mode: atomic\n',
                        'mode: atomic\na.go:1.1,2.2 1 0\n', 'mode: atomic\ninvalid\n'):
            self.coverage.write_text(content)
            with self.subTest(content=content), self.assertRaises((AssertionError, runner.TierError)):
                assert_fast_report(self.report, self.entries, self.coverage)
        self.coverage.unlink()
        with self.assertRaises(runner.TierError):
            assert_fast_report(self.report, self.entries, self.coverage)

    def test_controlled_listing_requires_all_105_discovered_roots(self):
        report = runner.build_selection(self.packages, self.entries, 'controlled')
        report.update(success=True, list_only=True)
        assert_controlled_listing(report, self.entries)
        report['selected_roots']['./pkg/api'].pop()
        with self.assertRaises(AssertionError):
            assert_controlled_listing(report, self.entries)


class ReviewBuildWiringTests(unittest.TestCase):
    """Dependency-free structural contracts for CI, manual targets and guides."""

    @classmethod
    def setUpClass(cls):
        cls.root = Path(__file__).resolve().parents[2]
        cls.workflow = (cls.root / '.github/workflows/build.yml').read_text()
        cls.makefile = (cls.root / 'Makefile').read_text()

    def test_review_branch_conditions_and_unchanged_full_main_command(self):
        condition = ('if [[ "${{ github.event_name }}" == "pull_request" ]] || '
                     '[[ "${{ github.event_name }}" == "push" && '
                     '"${{ github.ref }}" != "refs/heads/main" ]]; then')
        block = re.search(r'        run: \|\n          if .*?\n          fi', self.workflow, re.S)
        self.assertIsNotNone(block)
        self.assertIn(condition, block.group())
        self.assertIn('            python3 tests/testtiers/runner.py fast --count 1 --coverage coverage.out --report test-tier-results.json\n'
                      '          else\n            go test -v -coverprofile=coverage.out ./...\n', block.group())
        self.assertIn("branches: ['**']", self.workflow)
        self.assertIn('branches: [main, goadk_migration]', self.workflow)
        self.assertNotIn('continue-on-error', self.workflow)

    def test_selector_checks_and_tier_labeled_optional_report_artifact(self):
        self.assertIn("run: python3 -m unittest discover -s tests/testtiers -p '*_test.py'", self.workflow)
        self.assertIn('run: go tool cover -func=coverage.out | tail -1', self.workflow)
        self.assertIn('if: always()\n        uses: actions/upload-artifact@v7', self.workflow)
        self.assertIn("name: go-test-${{ github.event_name == 'push' && github.ref == 'refs/heads/main' && 'full' || 'fast' }}-evidence", self.workflow)
        self.assertIn('path: |\n            coverage.out\n            test-tier-results.json\n          if-no-files-found: warn', self.workflow)

    def test_existing_frontend_native_build_extension_and_cache_checks(self):
        for text in ('name: Build\n', 'contents: read', 'runs-on: ubuntu-latest',
                     "node-version: '24'", "cache: 'npm'", 'cache-dependency-path: web/package-lock.json',
                     'npm ci\n          npm run build', 'run: npm test\n        working-directory: web',
                     'go-version-file:', 'cache: false', 'run: go mod download',
                     'touch web/embed.go\n          go clean -cache\n          go build -v -o astonish .',
                     'sudo apt-get install -y --no-install-recommends build-essential ripgrep',
                     'make -C pkg/codeintel/native', 'test -f pkg/codeintel/native/dist/libastonish-treesitter.so',
                     'ASTONISH_TREESITTER_LIB: ${{ github.workspace }}/pkg/codeintel/native/dist/libastonish-treesitter.so',
                     'name: Build Extension', 'cache-dependency-path: extension/package-lock.json',
                     'run: npm run typecheck\n        working-directory: extension',
                     'run: npm test\n        working-directory: extension',
                     'run: npm run build\n        working-directory: extension'):
            with self.subTest(text=text):
                self.assertIn(text, self.workflow)

    def recipe(self, target):
        match = re.search(r'^' + re.escape(target) + r':[^\n]*\n((?:\t[^\n]*\n)+)', self.makefile, re.M)
        self.assertIsNotNone(match, target)
        return match.group(1)

    def test_manual_targets_full_default_and_existing_tagged_commands(self):
        self.assertIn('test: test-unit', self.makefile)
        self.assertIn('\tgo test ./...\n', self.recipe('test-unit'))
        self.assertIn('cd $(WEB_DIR) && npm test -- --run', self.recipe('test-unit'))
        self.assertIn('.PHONY: test-pr test-controlled', self.makefile)
        self.assertEqual(self.recipe('test-pr'),
                         "\tpython3 -m unittest discover -s tests/testtiers -p '*_test.py'\n"
                         '\tpython3 tests/testtiers/runner.py fast --count 1\n'
                         '\tcd $(WEB_DIR) && npm test -- --run\n')
        self.assertEqual(self.recipe('test-controlled'), '\tpython3 tests/testtiers/runner.py controlled --count 1\n')
        self.assertIn('go test -tags=pty -timeout=15m ./cmd/astonish/...', self.recipe('test-pty'))
        self.assertIn('go test -tags=integration -count=1 -timeout=10m ./...', self.recipe('test-integration'))
        self.assertIn('golangci-lint run --timeout=5m', self.recipe('lint'))
        self.assertIn('go test -tags=e2e -count=1 -p 1 -timeout=15m', self.recipe('test-e2e'))

    def test_guides_document_commands_and_reduced_review_coverage(self):
        for path in ('AGENTS.md', 'tests/AGENTS.md', 'docs/TESTING.md', 'docs/architecture/testing.md'):
            with self.subTest(path=path):
                text = (self.root / path).read_text()
                for command in ('make test-pr', 'make test-controlled', 'make test-unit', 'go test ./...'):
                    self.assertIn(command, text)
                self.assertIn('pre-merge integration coverage', text)
                self.assertIn('pre-merge controlled-integration enforcement are deferred', text)
                self.assertIn('controlled_integration.json', text)
                self.assertIn('fast', text)
                self.assertIn('main', text)


if __name__ == '__main__':
    unittest.main()
