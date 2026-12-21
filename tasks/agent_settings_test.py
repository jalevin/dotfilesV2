import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location('agent_settings', ROOT / 'tasks/agent-settings.py')
settings = importlib.util.module_from_spec(spec)
spec.loader.exec_module(settings)


class AgentSettingsTests(unittest.TestCase):
    def run_task(self, home, machine, check=False):
        env = dict(os.environ, HOME=str(home), CODEX_HOME=str(home / '.codex'), MISE_ENV=machine)
        env.pop('CHECK', None)
        if check:
            env['CHECK'] = '1'
        return subprocess.run(
            [sys.executable, str(ROOT / 'tasks/agent-settings.py')], env=env,
            capture_output=True, text=True, timeout=60,
        )

    def test_machine_switch_preserves_runtime_state_and_check_is_read_only(self):
        with tempfile.TemporaryDirectory() as directory:
            home = Path(directory)
            (home / '.codex').mkdir()
            codex = home / '.codex/config.toml'
            codex.write_text('''# Preserve this comment and this retired Hive path.
[projects."/old/hive/worktree"]
trust_level = "trusted"
[mcp_servers.custom]
url = "http://localhost:9999/mcp"
[mcp_servers.hive-drive]
url = "http://localhost:9998/mcp/drive"
[desktop]
customPreference = true
''')
            (home / '.claude').mkdir()
            claude = home / '.claude/settings.json'
            claude.write_text(json.dumps({'customPreference': True, 'enabledPlugins': {'mine@local': True}}))
            local = home / '.claude/settings.local.json'
            local.write_text('{"model":"local-model"}')

            claude_state = home / '.claude.json'
            claude_state.write_text(json.dumps({
                'projects': {'/some/project': {'customPreference': True}},
                'mcpServers': {
                    'hive-drive': {'type': 'http', 'url': 'http://localhost:9998/mcp/drive'},
                    'custom': {'type': 'http', 'url': 'http://localhost:9999/mcp'},
                },
            }))
            before = {p: p.read_bytes() for p in (codex, claude, claude_state, local)}
            result = self.run_task(home, 'grafana', check=True)
            self.assertEqual(result.returncode, 1, result.stderr)
            self.assertEqual(before, {p: p.read_bytes() for p in before})
            self.assertFalse(list(home.glob('*/dotfiles-backups')))

            result = self.run_task(home, 'grafana')
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn('airbud-mcp-prod', codex.read_text())
            self.assertNotIn('localhost:9998', codex.read_text())
            self.assertIn('drive,layout', codex.read_text())
            state = json.loads(claude_state.read_text())
            old_state = json.loads(before[claude_state])
            self.assertEqual(state['projects'], old_state['projects'])
            self.assertEqual(state['mcpServers']['custom'], old_state['mcpServers']['custom'])
            self.assertEqual(state['mcpServers']['hive-drive'], {
                'type': 'stdio', 'command': 'hive', 'args': ['mcp', 'serve', '--toolset', 'drive,layout'],
            })
            self.assertEqual(state['mcpServers']['hive-desktop']['type'], 'stdio')
            self.assertTrue(json.loads(claude.read_text())['enabledPlugins']['grafana-enghub@grafana-ai-kit'])
            servers = json.loads((home / '.claude.json').read_text())['mcpServers']
            self.assertEqual(servers['grot'], {'type': 'http', 'url': 'https://grot.wardbekker.com/mcp'})
            self.assertIn('grot.wardbekker.com', codex.read_text())
            self.assertEqual(self.run_task(home, 'grafana', check=True).returncode, 0)

            result = self.run_task(home, 'personal')
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertNotIn('airbud-mcp-prod', codex.read_text())
            self.assertNotIn('grot.wardbekker.com', codex.read_text())
            self.assertNotIn('grot', json.loads((home / '.claude.json').read_text())['mcpServers'])
            for value in ('# Preserve this comment', '/old/hive/worktree', 'localhost:9999', 'customPreference'):
                self.assertIn(value, codex.read_text())
            current = json.loads(claude.read_text())
            self.assertTrue(current['customPreference'])
            self.assertTrue(current['enabledPlugins']['mine@local'])
            self.assertFalse(current['enabledPlugins']['grafana-enghub@grafana-ai-kit'])
            self.assertNotIn('grafana-ai-kit', current['extraKnownMarketplaces'])
            self.assertTrue(current['enabledPlugins']['plannotator@plannotator'])
            self.assertEqual(local.read_bytes(), before[local])
            self.assertEqual(self.run_task(home, 'personal', check=True).returncode, 0)

    def test_migration_copies_state_without_writing_through_symlink(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            source = root / 'source.json'
            source.write_text('{"local":true}')
            target = root / 'settings.json'
            target.symlink_to(source)
            self.assertTrue(settings.detach(target, source, check=True))
            self.assertTrue(target.is_symlink())
            settings.detach(target, source, check=False)
            self.assertFalse(target.is_symlink())
            self.assertEqual(target.read_bytes(), source.read_bytes())
            settings.atomic_write(target, b'{"updated":true}', target.read_bytes())
            self.assertEqual(source.read_text(), '{"local":true}')
            other = root / 'other.json'
            other.symlink_to(source)
            with self.assertRaises(RuntimeError):
                settings.detach(other, root / 'unmanaged.json', check=False)

    def test_claude_migration_recovers_missing_legacy_source(self):
        with tempfile.TemporaryDirectory() as directory:
            home = Path(directory)
            target = home / '.claude/settings.json'
            target.parent.mkdir()
            target.symlink_to(ROOT / 'home/.claude/settings.json')
            desired = {'attribution': {'commit': '', 'pr': ''}}
            self.assertEqual(settings.configure_claude(home, desired, check=True), 1)
            self.assertTrue(target.is_symlink())
            settings.configure_claude(home, desired, check=False)
            self.assertFalse(target.is_symlink())
            self.assertEqual(json.loads(target.read_text()), desired)
            self.assertEqual(settings.configure_claude(home, desired, check=True), 0)

    def test_claude_managed_preferences_preserve_selected_model(self):
        with tempfile.TemporaryDirectory() as directory:
            home = Path(directory)
            target = home / '.claude/settings.json'
            target.parent.mkdir()
            target.write_text('{"model":"my-selected-model"}')
            shared = json.loads((ROOT / 'home/.ai/settings/shared.json').read_text())
            self.assertNotIn('model', shared['claude'])
            settings.configure_claude(home, shared['claude'], check=False)
            current = json.loads(target.read_text())
            self.assertEqual(current['model'], 'my-selected-model')
            self.assertEqual(current['attribution'], shared['claude']['attribution'])


if __name__ == '__main__':
    unittest.main()
