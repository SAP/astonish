"""Real subprocess evidence tests using the API's unchanged isolation helper."""
import importlib.util
import io
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

spec = importlib.util.spec_from_file_location('driver', Path(__file__).with_name('bots_acceptance_driver.py'))
driver = importlib.util.module_from_spec(spec)
spec.loader.exec_module(driver)


class IsolatedWorkflowEvidenceAcceptanceTests(unittest.TestCase):
    helper_path = "pkg/api/bot_isolated_workflow_test.go"
    helper_package = "package api_test"

    @classmethod
    def setUpClass(cls):
        cls.temporary = tempfile.TemporaryDirectory(prefix='astonish-isolation-driver-')
        cls.root = Path(cls.temporary.name)
        cls.root.joinpath('go.mod').write_text('module isolationfixture\n\ngo 1.25.0\n')
        helper = Path(__file__).resolve().parents[2] / cls.helper_path
        cls.root.joinpath('isolated_test.go').write_text(helper.read_text().replace(cls.helper_package, 'package isolationfixture', 1))
        cls.root.joinpath('fixture.go').write_text('package isolationfixture\nfunc observedWork() int { return 42 }\n')
        cls.root.joinpath('fixture_test.go').write_text('''package isolationfixture
import "testing"
func TestObservedMatrix(t *testing.T) {
    if runIsolatedBotWorkflow(t) { return }
    t.Run("personal", func(t *testing.T) {
        t.Run("leaf", func(t *testing.T) { t.Log("observed child diagnostic"); if observedWork() != 42 { t.Fatal("work did not execute") } })
    })
    t.Run("team/leaf", func(t *testing.T) { if observedWork() != 42 { t.Fatal("work did not execute") } })
    for i := 0; i < 2; i++ { t.Run("duplicate", func(t *testing.T) { if observedWork() != 42 { t.Fatal("work did not execute") } }) }
}
func TestObservedFailure(t *testing.T) {
    if runIsolatedBotWorkflow(t) { return }
    t.Run("leaf", func(t *testing.T) { t.Fatal("actual child assertion failed") })
}
func TestObservedSkip(t *testing.T) {
    if runIsolatedBotWorkflow(t) { return }
    t.Run("leaf", func(t *testing.T) { t.Skip("actual child skipped") })
}
''')
        cls.binary = cls.root / 'fixture.test'
        result = subprocess.run(['go', 'test', '-c', '-cover', '-o', str(cls.binary), '.'], cwd=cls.root, capture_output=True, text=True, timeout=90)
        if result.returncode:
            cls.temporary.cleanup()
            raise AssertionError(result.stdout + result.stderr)

    @classmethod
    def tearDownClass(cls):
        cls.temporary.cleanup()

    def execute(self, target, direct=False, coverage=None):
        env = os.environ.copy()
        env.pop('ASTONISH_TEST_ISOLATED_API_BOT_WORKFLOW', None)
        if direct:
            env['ASTONISH_TEST_ISOLATED_API_BOT_WORKFLOW'] = target
        args = ['go', 'tool', 'test2json', '-t', '-p', 'github.com/SAP/astonish/pkg/api', str(self.binary), '-test.v=test2json', '-test.run=^' + target + '$', '-test.timeout=30s']
        if coverage:
            args.append('-test.gocoverdir=' + str(coverage))
        return subprocess.run(args, cwd=self.root, env=env, capture_output=True, text=True, timeout=45)

    def evidence(self, output, required):
        value = driver.ConsolidationEvidence(required, io.StringIO(), {})
        for line in output.splitlines():
            value.feed(line + '\n')
        return value

    def test_actual_child_paths_satisfy_exact_manifest_without_invented_parents(self):
        target = 'TestObservedMatrix'
        expected = [target, target + '/personal', target + '/personal/leaf', target + '/team/leaf', target + '/duplicate', target + '/duplicate#01']
        result = self.execute(target)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        evidence = self.evidence(result.stdout, expected)
        self.assertEqual(driver.consolidation_exact_errors(evidence, './pkg/api', expected), [])
        self.assertEqual({test for package, test in evidence.qualified_passes}, set(expected))
        self.assertTrue(driver.consolidation_exact_errors(evidence, './pkg/api', expected + [target + '/team']))
        self.assertNotIn(target + '/personal#01', result.stdout)
        self.assertIn('5 verified child subtests', result.stdout)
        self.assertIn('observed child diagnostic', result.stdout)

    def test_child_failure_and_skip_never_become_successful_leaf_evidence(self):
        for target in ('TestObservedFailure', 'TestObservedSkip'):
            with self.subTest(target=target):
                result = self.execute(target)
                self.assertNotEqual(result.returncode, 0, result.stdout)
                required = [target, target + '/leaf']
                evidence = self.evidence(result.stdout, required)
                self.assertTrue(driver.consolidation_exact_errors(evidence, './pkg/api', required))
                self.assertFalse(evidence.qualified_passes)

    def test_child_coverage_is_forwarded_and_observed_body_blocks_are_not_lost(self):
        covered = {}
        for mode in ('direct', 'isolated'):
            directory = self.root / ('coverage-' + mode)
            directory.mkdir()
            result = self.execute('TestObservedMatrix', direct=mode == 'direct', coverage=directory)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            counters = list(directory.glob('covcounters.*'))
            self.assertGreaterEqual(len(counters), 1 if mode == 'direct' else 2)
            profile = self.root / (mode + '.cover')
            subprocess.run(['go', 'tool', 'covdata', 'textfmt', '-i=' + str(directory), '-o=' + str(profile)], cwd=self.root, check=True, capture_output=True, text=True, timeout=30)
            covered[mode] = {line.rsplit(' ', 1)[0] for line in profile.read_text().splitlines()[1:] if int(line.rsplit(' ', 1)[1]) > 0}
        self.assertTrue(covered['direct'])
        self.assertEqual(covered['direct'], covered['isolated'])


class InternalIsolatedWorkflowEvidenceAcceptanceTests(IsolatedWorkflowEvidenceAcceptanceTests):
    helper_path = "pkg/api/bot_isolated_internal_workflow_test.go"
    helper_package = "package api"


if __name__ == '__main__':
    unittest.main()
