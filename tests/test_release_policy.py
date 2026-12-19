"""在临时 Git 仓库验证发版门禁，不推送远端、不创建 GitHub Release。"""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

ROOT=Path(__file__).resolve().parents[1]
sys.path.insert(0,str(ROOT/'scripts'))
from release_version import parse_version,version_key

class ReleasePolicyTest(unittest.TestCase):
    def setUp(self):
        self.temp=tempfile.TemporaryDirectory(prefix='release-policy-test-')
        self.addCleanup(self.temp.cleanup)
        self.repo=Path(self.temp.name)
        self.env=dict(os.environ,GIT_CONFIG_GLOBAL='/dev/null',GIT_CONFIG_NOSYSTEM='1',GIT_AUTHOR_NAME='Policy test',GIT_AUTHOR_EMAIL='policy@example.invalid',GIT_COMMITTER_NAME='Policy test',GIT_COMMITTER_EMAIL='policy@example.invalid')
        self.env.pop('GITHUB_OUTPUT',None)
        self.git('init','-b','main')
        self.commit('base','base')
        self.main=self.git('rev-parse','HEAD')
        self.git('update-ref','refs/remotes/origin/main',self.main)
        self.git('switch','-c','dev')
        self.commit('dev','dev')
        self.dev=self.git('rev-parse','HEAD')
        self.git('update-ref','refs/remotes/origin/dev',self.dev)
    def git(self,*args):
        return subprocess.check_output(['git','-c','core.hooksPath=/dev/null',*args],cwd=self.repo,env=self.env,text=True,stderr=subprocess.DEVNULL).strip()
    def commit(self,name,content):
        (self.repo/name).write_text(content)
        self.git('add',name);self.git('commit','-m',name)
    def check(self,tag,commit,success=True,publish=False):
        self.git('tag','-a',tag,commit,'-m','test release')
        self.git('switch','--detach',tag)
        result=subprocess.run([sys.executable,str(ROOT/'scripts/check-release-policy.py'),tag]+(['--publish'] if publish else []),cwd=self.repo,env=self.env,text=True,capture_output=True)
        self.assertEqual(result.returncode==0,success,result.stdout+result.stderr)
        return json.loads(result.stdout) if success else result
    def test_correct_main_and_dev_releases(self):
        stable=self.check('v1.0.0',self.main)
        self.assertEqual(stable,{'source_branch':'main','prerelease':False})
        preview=self.check('v1.1.0-dev.1',self.dev)
        self.assertEqual(preview,{'source_branch':'dev','prerelease':True})
    def test_wrong_branch_and_feature_commit_rejected(self):
        self.check('v1.1.0',self.dev,False)
        self.check('v1.0.1-dev.1',self.main,False)
        self.git('switch','-c','feature-test',self.dev)
        self.commit('feature','unmerged')
        self.check('v2.0.0-dev.1','HEAD',False)
        self.check('v2.0.0','HEAD',False)
    def test_publish_allows_main_to_advance_but_not_rewrite(self):
        self.git('switch','main');self.commit('fix','fix')
        tip=self.git('rev-parse','HEAD');self.git('update-ref','refs/remotes/origin/main',tip)
        self.check('v1.0.0',self.main,False)
        self.assertFalse(self.check('v1.0.1',self.main,publish=True)['prerelease'])
        unrelated=self.git('commit-tree',self.git('rev-parse','HEAD^{tree}'),'-m','unrelated main')
        self.git('update-ref','refs/remotes/origin/main',unrelated)
        self.check('v1.0.2',self.main,False,publish=True)
    def test_head_must_match_tag(self):
        self.git('tag','v1.0.0',self.main)
        result=subprocess.run([sys.executable,str(ROOT/'scripts/check-release-policy.py'),'v1.0.0'],cwd=self.repo,env=self.env,capture_output=True)
        self.assertNotEqual(result.returncode,0)
    def test_fetch_refreshes_source_and_writes_job_outputs(self):
        remote=self.repo/'remote.git'
        self.git('init','--bare',str(remote))
        self.git('remote','add','origin',str(remote))
        self.git('push','origin','main:main','dev:dev')
        self.git('tag','v1.0.0',self.main);self.git('switch','--detach','v1.0.0')
        self.git('update-ref','refs/remotes/origin/main',self.dev)
        output=self.repo/'job-output';env=dict(self.env,GITHUB_OUTPUT=str(output))
        result=subprocess.run([sys.executable,str(ROOT/'scripts/check-release-policy.py'),'v1.0.0','--fetch'],cwd=self.repo,env=env,text=True,capture_output=True)
        self.assertEqual(result.returncode,0,result.stderr)
        self.assertEqual(output.read_text(),'source_branch=main\nprerelease=false\n')

    def test_numeric_semver_and_invalid_versions(self):
        self.assertGreater(version_key('v1.10.0-dev.1'),version_key('v1.9.9'))
        self.assertGreater(version_key('v1.1.0-dev.10'),version_key('v1.1.0-dev.9'))
        self.assertLess(version_key('v1.0.0-dev.99'),version_key('v1.0.0'))
        for value in ['v1.0','v01.0.0','v1.0.0-dev.0','v1.0.0-rc.1','v1.0.0.20260413125912']:
            with self.assertRaises(ValueError):parse_version(value)

if __name__=='__main__':unittest.main()
