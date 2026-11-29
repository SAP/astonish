#!/usr/bin/env python3
"""Exact ordinary-Go-test tiers. No tags, shell commands, or test rewrites.

Discovery executes go list and go test -list only; --list never runs test bodies.
Reports are evidence for the named tier, not full integration acceptance.
"""
import argparse
import concurrent.futures
import json
import math
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
import tempfile
import threading
import time

ROOT = Path(__file__).resolve().parents[2]
MANIFEST = Path(__file__).with_name('manifest.json')
TEST_NAME = re.compile(r'Test(?:[A-Z0-9_][A-Za-z0-9_]*)?\Z', re.ASCII)
PACKAGE = re.compile(r'\./[A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)*\Z')
TERMINAL = {'pass', 'fail', 'skip'}


class TierError(Exception):
    pass


def load_manifest(path=MANIFEST):
    try:
        data = json.loads(Path(path).read_text())
    except (OSError, ValueError) as exc:
        raise TierError(f'invalid manifest: {exc}') from exc
    if not isinstance(data, dict) or type(data.get('schema_version')) is not int or data['schema_version'] != 1:
        raise TierError('unsupported manifest schema_version')
    entries = data.get('controlled')
    if not isinstance(entries, list) or not entries:
        raise TierError('manifest must contain controlled entries')
    keys = set()
    for entry in entries:
        if not isinstance(entry, dict) or set(entry) != {'package', 'test', 'source', 'rationale'}:
            raise TierError('invalid controlled entry fields')
        if not all(isinstance(v, str) and v.strip() for v in entry.values()):
            raise TierError('empty or non-string controlled entry')
        package, name = entry['package'], entry['test']
        if not PACKAGE.fullmatch(package) or '..' in package.split('/') or not TEST_NAME.fullmatch(name):
            raise TierError(f'illegal package/test identifier: {package}:{name}')
        source = Path(entry['source'])
        if source.is_absolute() or '..' in source.parts or source.parent.as_posix() != package[2:] or not source.name.endswith('_test.go'):
            raise TierError(f'invalid declaration source: {source}')
        key = (package, name)
        if key in keys:
            raise TierError(f'duplicate controlled root: {key}')
        keys.add(key)
    return entries


def json_objects(text):
    decoder = json.JSONDecoder()
    pos = 0
    while pos < len(text):
        if text[pos].isspace():
            pos += 1
            continue
        try:
            value, pos = decoder.raw_decode(text, pos)
        except ValueError as exc:
            raise TierError('malformed go list JSON') from exc
        if not isinstance(value, dict):
            raise TierError('non-object go list JSON')
        yield value


def checked_capture(argv, root):
    try:
        result = subprocess.run(argv, cwd=root, text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=False)
    except OSError as exc:
        raise TierError(f'cannot start {argv[0]}: {exc}') from exc
    if result.returncode:
        raise TierError(f'discovery failed ({result.returncode}): {argv}\n{result.stderr}\n{result.stdout}')
    return result.stdout


def discover(root=ROOT, capture=checked_capture):
    packages = {}
    imports = {}
    for item in json_objects(capture(['go', 'list', '-json', './...'], root)):
        if item.get('Error') or item.get('Incomplete'):
            raise TierError(f'incomplete package discovery: {item}')
        try:
            relative = Path(item['Dir']).resolve().relative_to(Path(root).resolve()).as_posix()
            package = '.' if relative == '.' else './' + relative
            identity = item['ImportPath']
        except (KeyError, ValueError, TypeError) as exc:
            raise TierError('invalid package identity') from exc
        if package in packages or identity in imports:
            raise TierError('duplicate package identity')
        packages[package] = {'import_path': identity, 'tests': [], 'has_test_files': bool(item.get('TestGoFiles') or item.get('XTestGoFiles'))}
        imports[identity] = package
    if not packages:
        raise TierError('go list discovered no ordinary packages')
    # Grouped discovery compiles/initializes test binaries, but -list runs no bodies.
    output = capture(['go', 'test', '-json', '-list', '^Test', *sorted(packages)], root)
    completed = set()
    for line in output.splitlines():
        event = decode_event(line)
        identity = event.get('Package')
        if identity not in imports:
            raise TierError(f'unknown discovery package: {identity}')
        package = imports[identity]
        if event.get('Test'):
            raise TierError('discovery unexpectedly executed a test')
        if event['Action'] == 'output':
            for name in event.get('Output', '').splitlines():
                if TEST_NAME.fullmatch(name):
                    if name in packages[package]['tests']:
                        raise TierError(f'duplicate discovered root: {package}:{name}')
                    packages[package]['tests'].append(name)
        elif event['Action'] in TERMINAL:
            if event['Action'] == 'fail' or package in completed:
                raise TierError(f'failed/duplicate discovery completion: {package}')
            completed.add(package)
    if completed != set(packages):
        raise TierError('missing package discovery completion')
    for value in packages.values():
        value['tests'].sort()
    return packages


def selector(names):
    return '^(' + '|'.join(re.escape(n) for n in sorted(names)) + ')$' if names else '^$'


def build_selection(packages, entries, tier, package=None, run=None, count=1):
    if tier not in {'fast', 'controlled'} or type(count) is not int or count <= 0:
        raise TierError('invalid tier or nonpositive count')
    controlled = {}
    for entry in entries:
        p, name = entry['package'], entry['test']
        if p not in packages or name not in packages[p]['tests']:
            raise TierError(f'stale controlled root: {p}:{name}')
        controlled.setdefault(p, set()).add(name)
    if package is not None and package not in packages:
        raise TierError(f'unknown ordinary package: {package}')
    try:
        pattern = re.compile(run) if run is not None else None
    except re.error as exc:
        raise TierError(f'invalid --run regex: {exc}') from exc
    selected, excluded, groups = {}, {}, {}
    for p in sorted(packages):
        tests = set(packages[p]['tests'])
        boundary = controlled.get(p, set())
        eligible = tests - boundary if tier == 'fast' else tests & boundary
        excluded[p] = sorted(tests - eligible)
        if package is not None and p != package:
            continue
        names = sorted(n for n in eligible if pattern is None or pattern.search(n))
        if tier == 'controlled' and not names:
            continue
        if pattern is not None and not names:
            continue
        selected[p] = names
        skip = selector(boundary) if tier == 'fast' and boundary else None
        run_selector = selector(names) if tier == 'controlled' or pattern is not None else None
        groups.setdefault((skip, run_selector), []).append(p)
    if not selected or ((package is not None or pattern is not None or tier == 'controlled') and not any(selected.values())):
        raise TierError('requested selection is empty')
    commands = []
    for (skip, run_selector), paths in groups.items():
        argv = ['go', 'test', '-json', f'-count={count}']
        if skip:
            argv += ['-skip', skip]
        if run_selector:
            argv += ['-run', run_selector]
        commands.append({'argv': argv + paths, 'packages': paths})
    return {'schema_version': 1, 'tier': tier, 'count': count, 'selected_roots': selected,
            'excluded_roots': excluded, 'commands': commands, 'discovered_packages': packages, 'packages': {}, 'observed_tests': [],
            'wall_seconds': 0, 'coverage_path': None, 'errors': []}


def decode_event(line):
    try:
        event = json.loads(line)
    except ValueError as exc:
        raise TierError(f'malformed go test JSON: {line[:200]}') from exc
    actions = {'start', 'run', 'pause', 'cont', 'output', 'pass', 'fail', 'skip', 'build-output', 'build-fail'}
    if not isinstance(event, dict) or event.get('Action') not in actions or not isinstance(event.get('Package'), str):
        raise TierError('invalid go test JSON event')
    if 'Test' in event and (not isinstance(event['Test'], str) or not event['Test']):
        raise TierError('invalid test event name')
    if 'Elapsed' in event and (type(event['Elapsed']) not in (int, float) or event['Elapsed'] < 0 or not math.isfinite(event['Elapsed'])):
        raise TierError('invalid event elapsed time')
    return event


class Evidence:
    def __init__(self, command, report, packages):
        self.command = command
        self.report = report
        self.identities = {packages[p]['import_path']: p for p in command['packages']}
        self.completions = {}
        self.tests = []
        self.active = set()
        self.finishes = {}

    def feed(self, line):
        event = decode_event(line)
        if event['Package'] not in self.identities:
            raise TierError(f'unexpected execution package: {event["Package"]}')
        p = self.identities[event['Package']]
        name, action = event.get('Test'), event['Action']
        if name:
            root = name.split('/', 1)[0]
            if self.report['tier'] == 'fast' and root in self.report['excluded_roots'][p]:
                raise TierError(f'excluded root/descendant executed: {p}:{name}')
            if root.startswith('Test') and root not in self.report['selected_roots'][p]:
                raise TierError(f'unselected root executed: {p}:{name}')
            if '/' not in name and root.startswith('Test'):
                key = (p, name)
                if action == 'run':
                    if key in self.active:
                        raise TierError(f'duplicate active root: {key}')
                    self.active.add(key)
                elif action in TERMINAL:
                    if key not in self.active:
                        raise TierError(f'root completion without run: {key}')
                    self.active.remove(key)
                    self.finishes.setdefault(key, []).append(action)
                    self.tests.append({'package': p, 'test': name, 'status': action, 'elapsed': event.get('Elapsed')})
        elif action in TERMINAL:
            if p in self.completions:
                raise TierError(f'duplicate package completion: {p}')
            self.completions[p] = {'status': action, 'elapsed': event.get('Elapsed')}

    def validate(self, exit_code):
        if exit_code != 0:
            raise TierError(f'go test command failed/canceled: exit {exit_code}')
        if set(self.completions) != set(self.command['packages']):
            raise TierError('missing package completion evidence')
        for p, result in self.completions.items():
            if result['status'] == 'fail':
                raise TierError(f'package failed: {p}')
            if result['status'] == 'skip' and self.report['selected_roots'][p]:
                raise TierError(f'test-bearing selected package skipped: {p}')
        if self.active:
            raise TierError('missing test completion evidence')
        for p in self.command['packages']:
            for name in self.report['selected_roots'][p]:
                statuses = self.finishes.get((p, name), [])
                if len(statuses) != self.report['count']:
                    raise TierError(f'missing requested root execution: {p}:{name}')
                if self.report['tier'] == 'controlled' and any(s != 'pass' for s in statuses):
                    raise TierError(f'controlled root did not pass: {p}:{name}')
                if 'fail' in statuses:
                    raise TierError(f'root failed: {p}:{name}')


def atomic_write(path, content):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    temporary = None
    try:
        with tempfile.NamedTemporaryFile(mode='w', dir=path.parent, prefix=path.name + '.', delete=False) as handle:
            temporary = Path(handle.name)
            handle.write(content)
            handle.flush()
            os.fsync(handle.fileno())
        os.replace(temporary, path)
    finally:
        if temporary is not None:
            temporary.unlink(missing_ok=True)


def merge_coverage(profiles, destination):
    """profiles: (path, allow_missing_for_confirmed_no_test_files) pairs."""
    blocks = {}
    line_pattern = re.compile(r'(.+):(\d+)\.(\d+),(\d+)\.(\d+) (\d+) (\d+)\Z')
    for path, allow_missing in profiles:
        path = Path(path)
        if not path.exists():
            if allow_missing:
                continue
            raise TierError(f'missing coverage profile: {path}')
        lines = path.read_text().splitlines()
        if not lines or lines[0] != 'mode: atomic':
            raise TierError(f'coverage must have mode: atomic: {path}')
        seen = set()
        for line in lines[1:]:
            match = line_pattern.fullmatch(line)
            if not match:
                raise TierError(f'malformed coverage block: {line}')
            file, sl, sc, el, ec, statements, counter = match.groups()
            coords = tuple(map(int, (sl, sc, el, ec)))
            if min(coords) <= 0 or coords[:2] > coords[2:]:
                raise TierError(f'invalid coverage coordinates: {line}')
            key = (file, *coords)
            if key in seen:
                raise TierError(f'duplicate coverage block in profile: {line}')
            seen.add(key)
            statements, counter = int(statements), int(counter)
            if key in blocks and blocks[key][0] != statements:
                raise TierError(f'coverage statement count mismatch: {key}')
            blocks[key] = (statements, blocks.get(key, (statements, 0))[1] + counter)
    output = ['mode: atomic']
    for (file, sl, sc, el, ec), (statements, counter) in sorted(blocks.items()):
        output.append(f'{file}:{sl}.{sc},{el}.{ec} {statements} {counter}')
    atomic_write(destination, '\n'.join(output) + '\n')


class ProcessRegistry:
    def __init__(self):
        self.lock = threading.Lock()
        self.processes = set()
        self.cancelled = threading.Event()

    def terminate(self, process):
        if process.poll() is not None:
            return
        try:
            if os.name == 'posix':
                os.killpg(process.pid, signal.SIGTERM)
            else:
                process.terminate()
            process.wait(timeout=3)
        except subprocess.TimeoutExpired:
            if os.name == 'posix':
                os.killpg(process.pid, signal.SIGKILL)
            else:
                process.kill()
            process.wait()
        except ProcessLookupError:
            pass

    def cancel(self):
        with self.lock:
            self.cancelled.set()
            processes = list(self.processes)
        for process in processes:
            self.terminate(process)


def execute_command(command, report, packages, root, registry, popen=subprocess.Popen):
    evidence = Evidence(command, report, packages)
    errors = []
    process = None
    try:
        with registry.lock:
            if registry.cancelled.is_set():
                raise TierError('command canceled before start')
            process = popen(command['argv'], cwd=root, stdout=subprocess.PIPE, stderr=None,
                            text=True, bufsize=1, start_new_session=(os.name == 'posix'))
            registry.processes.add(process)
        for line in process.stdout:
            # Preserve incremental Go output instead of buffering a test campaign.
            print(line, end='', flush=True)
            evidence.feed(line)
        exit_code = process.wait()
        evidence.validate(exit_code)
    except (TierError, OSError) as exc:
        errors.append(str(exc))
        if process is not None:
            registry.terminate(process)
        exit_code = process.returncode if process is not None else None
    finally:
        if process is not None:
            with registry.lock:
                registry.processes.discard(process)
            process.stdout.close()
    return {'exit_code': exit_code, 'errors': errors, 'packages': evidence.completions, 'tests': evidence.tests}


def execute(report, packages, root=ROOT, coverage=None):
    registry = ProcessRegistry()
    started = time.monotonic()
    old_handlers = {}
    def interrupted(signum, frame):
        registry.cancel()
        raise KeyboardInterrupt
    if threading.current_thread() is threading.main_thread():
        for signum in (signal.SIGINT, signal.SIGTERM):
            old_handlers[signum] = signal.signal(signum, interrupted)
    try:
        with tempfile.TemporaryDirectory(prefix='astonish-testtiers-') as temporary:
            profiles = []
            for index, command in enumerate(report['commands']):
                if coverage:
                    path = Path(temporary) / f'{index}.cover'
                    command['argv'][4:4] = ['-covermode=atomic', f'-coverprofile={path}']
                    profiles.append((path, all(not packages[p]['has_test_files'] for p in command['packages'])))
            pool = concurrent.futures.ThreadPoolExecutor(max_workers=2)
            futures = []
            try:
                futures = [pool.submit(execute_command, c, report, packages, root, registry) for c in report['commands']]
                for command, future in zip(report['commands'], futures):
                    result = future.result()
                    command['exit_code'] = result['exit_code']
                    command['errors'] = result['errors']
                    report['errors'].extend(result['errors'])
                    report['packages'].update(result['packages'])
                    report['observed_tests'].extend(result['tests'])
            except KeyboardInterrupt:
                registry.cancel()
                report['errors'].append('interrupted: child process groups terminated')
                # Collect completed/canceled evidence so interruption is not success.
                for command, future in zip(report['commands'], futures):
                    result = future.result()
                    command['exit_code'] = result['exit_code']
                    command['errors'] = result['errors']
                    report['errors'].extend(result['errors'])
                    report['packages'].update(result['packages'])
                    report['observed_tests'].extend(result['tests'])
                return False
            finally:
                pool.shutdown(wait=True, cancel_futures=True)
            if coverage and not report['errors']:
                merge_coverage(profiles, coverage)
                report['coverage_path'] = str(Path(coverage).resolve())
        return not report['errors']
    except (TierError, OSError) as exc:
        report['errors'].append(str(exc))
        return False
    finally:
        report['wall_seconds'] = time.monotonic() - started
        for signum, handler in old_handlers.items():
            signal.signal(signum, handler)


def positive_count(value):
    try:
        count = int(value)
    except ValueError as exc:
        raise argparse.ArgumentTypeError('--count must be a positive integer') from exc
    if count <= 0:
        raise argparse.ArgumentTypeError('--count must be positive')
    return count


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('tier', choices=['fast', 'controlled'])
    parser.add_argument('--list', action='store_true', help='discover partition and planned argv without running bodies')
    parser.add_argument('--package')
    parser.add_argument('--run', help='Python regex narrowing eligible top-level Test names; exact Go selectors are generated')
    parser.add_argument('--count', type=positive_count, default=1)
    parser.add_argument('--coverage', type=Path)
    parser.add_argument('--report', type=Path)
    args = parser.parse_args(argv)
    report = None
    try:
        entries = load_manifest()
        packages = discover()
        report = build_selection(packages, entries, args.tier, args.package, args.run, args.count)
        success = True if args.list else execute(report, packages, coverage=args.coverage)
        report['list_only'] = args.list
        report['success'] = success
        if args.report:
            atomic_write(args.report, json.dumps(report, indent=2, sort_keys=True) + '\n')
        if args.list:
            print(json.dumps(report, indent=2, sort_keys=True))
        elif not success:
            print('\n'.join(report['errors']), file=sys.stderr)
        return 0 if success else 1
    except (TierError, OSError, KeyboardInterrupt) as exc:
        print(f'test tier selection failed: {exc}', file=sys.stderr)
        if args.report:
            failure = report or {'schema_version': 1, 'tier': args.tier, 'errors': []}
            failure['success'] = False
            failure['errors'].append(str(exc))
            atomic_write(args.report, json.dumps(failure, indent=2, sort_keys=True) + '\n')
        return 1


if __name__ == '__main__':
    sys.exit(main())
