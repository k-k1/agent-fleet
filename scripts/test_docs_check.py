"""Regression and positive-control fixtures for the shipped policy gate."""
import importlib.util
import json
import os
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("docs_check", Path(__file__).with_name("docs-check.py"))
check = importlib.util.module_from_spec(spec)
sys.modules[spec.name] = check
spec.loader.exec_module(check)


class DeployDecisionTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.cfn = f"{check.ECS_CFN_DIR}/30-ingress.yaml"
        self.en = "guide/ref/deploy-decisions.md"
        self.ja = "guide/ref/deploy-decisions.ja.md"
        self.table = (
            "| ID | Docker Compose | ECS | Kubernetes (GKE) |\n"
            "|---|---|---|---|\n"
            "| D-01 | `PUBLIC_DOMAIN` | `Fqdn` | `fqdn` |\n"
            "| D-10 | | | `project_id` |\n"
        )
        self.write(self.en, self.table)
        self.write(self.ja, self.table)
        self.write(check.COMPOSE_ENV_EXAMPLE, "PUBLIC_DOMAIN=console.example.com\nDOCKER_GID=999\n#OPTIONAL=\n")
        self.write(
            self.cfn,
            "Parameters:\n"
            "  Fqdn:\n    Type: String\n"
            "  Optional:\n    Type: String\n    Default: ''\n"
            "Resources:\n  Service:\n    Type: AWS::ECS::Service\n",
        )
        self.write(
            check.GKE_VARIABLES,
            'variable "fqdn" {\n  type = string\n}\n'
            'variable "project_id" { type = string }\n'
            'variable "optional_inline" { default = null }\n'
            'variable "optional_with_comment" { // This input has a default.\n'
            '  default = ""\n}\n'
            'variable "optional_with_comment_markers" {\n'
            '  description = "Markers such as \\"/*\\" and # are literal here."\n'
            '  default = null /* This comment comes after a real default. */\n}\n'
            'variable "optional_with_interpolation" {\n'
            '  description = "The interpolated marker ${"/*"} is literal here."\n'
            '  default = null /* This comment also comes after a real default. */\n}\n'
            'variable "optional_object" {\n  default = {\n    key = false\n  }\n}\n',
        )

    def write(self, path, body):
        target = self.root / path
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(body, encoding="utf-8")

    def errors(self):
        findings = check.Findings()
        with patch.object(check, "ROOT", str(self.root)), \
             patch.object(check, "GUIDE", str(self.root / "guide")), \
             patch.object(check, "_cache", {}):
            check.check_deploy_decisions(findings)
        return findings.errors

    def test_existing_choices_and_exceptions_pass(self):
        self.assertEqual(self.errors(), [])

    def test_new_input_in_each_source_requires_a_row(self):
        new_template = f"{check.ECS_CFN_DIR}/70-new.yaml"
        for source, addition, knob in (
            (check.COMPOSE_ENV_EXAMPLE, "NEW_INPUT=\n", "NEW_INPUT"),
            (new_template, "Parameters:\n  NewInput:\n    Type: String\n", "NewInput"),
            (check.GKE_VARIABLES, 'variable "new_input" { type = string }\n', "new_input"),
            (
                check.GKE_VARIABLES,
                'variable "with_comment" { # The operator supplies this.\n  type = string\n}\n',
                "with_comment",
            ),
            (
                check.GKE_VARIABLES,
                'variable "with_slash_comment" { // The operator supplies this.\n  type = string\n}\n',
                "with_slash_comment",
            ),
            (
                check.GKE_VARIABLES,
                'variable "with_heredoc" {\n'
                '  description = <<DECISION\n'
                '  default = "example"\n'
                '  DECISION\n'
                '  type = string\n}\n',
                "with_heredoc",
            ),
            (
                check.GKE_VARIABLES,
                'variable "with_block_comment" { /* The operator supplies this. */\n'
                '  type = string\n}\n',
                "with_block_comment",
            ),
            (
                check.GKE_VARIABLES,
                'variable "with_multiline_comment" { /*\n'
                '  default = "example"\n}\n'
                'variable "example_only" { type = string }\n*/\n'
                '  type = string\n}\n',
                "with_multiline_comment",
            ),
        ):
            with self.subTest(source=source, knob=knob):
                target = self.root / source
                original = target.read_text() if target.exists() else None
                self.write(source, (original or "") + addition)
                errors = self.errors()
                if original is None:
                    target.unlink()
                else:
                    self.write(source, original)
                self.assertEqual(len(errors), 2)
                self.assertTrue(all(f"{source} are missing from the table -> {knob}" in e for e in errors))

    def test_gke_heredoc_boundaries_leave_real_defaults_visible(self):
        self.write(
            check.GKE_VARIABLES,
            'variable "optional_description" {\n'
            '  description = <<-EXAMPLE-TEXT\n'
            '  EXAMPLE-TEXT-more\n'
            '}\n'
            'variable "example_only" { type = string }\n'
            '  EXAMPLE-TEXT\n'
            '  default = ""\n}\n'
            'variable "optional_default" {\n'
            '  default = <<VALUE\n'
            'example\n'
            'VALUE\n}\n'
            'variable "after_heredocs" { type = string }\n',
        )
        self.assertEqual(self.errors(), [
            f"{table}: required inputs from {check.GKE_VARIABLES} are missing from the table -> "
            "after_heredocs (add them to a decision row or DEPLOY_DECISION_ALLOWLIST)"
            for table in (self.en, self.ja)
        ])

    def test_gke_block_comments_leave_real_default_visible(self):
        self.write(
            check.GKE_VARIABLES,
            'variable "optional_with_leading_comments" { /* Opening comment. */\n'
            '  /* First. */ /* Second. */ default /* Before equals. */ = null\n}\n',
        )
        self.assertEqual(self.errors(), [])

    def test_missing_ja_choice_is_not_covered_by_prose_or_the_wrong_column(self):
        self.write(
            self.ja,
            self.table.replace("`Fqdn` | `fqdn`", "`Fqdn*` | `fqdn` `Fqdn`")
            + "\nMentioning `Fqdn` here does not document a choice.\n"
            + "\n<!--\n| D-02 | | `Fqdn` | |\n-->\n",
        )
        errors = self.errors()
        self.assertEqual(len(errors), 1)
        self.assertIn(f"{self.ja}: required inputs from {self.cfn} are missing from the table -> Fqdn", errors[0])


class GithubSlugTests(unittest.TestCase):
    """github_slug against ids GitHub actually rendered for docs/ headings."""

    def test_rendered_ids(self):
        for text, rendered in (
            ("1.7 できていること・いないこと", "17-できていることいないこと"),
            ("1.6 ポート&アダプタ（プラットフォーム依存の差し替え点）", "16-ポートアダプタプラットフォーム依存の差し替え点"),
            ("7.3 L1 Console 認証（AUTH 3 モード）", "73-l1-console-認証auth-3-モード"),
            ("5.1 公開面（Console ↔ CP）", "51-公開面console--cp"),
            ("Commits & PRs", "commits--prs"),
            ("snake_case — kept", "snake_case--kept"),
            ("A ⓘ B", "a-ⓘ-b"),  # an Alphabetic symbol (So) is kept
            ("🄰 ↔ Ⓩ 🅐 🆉 ⓪", "🄰--ⓩ-🅐-🆉-"),  # the kept ranges end where they should
        ):
            with self.subTest(text=text):
                self.assertEqual(check.github_slug(text), rendered)


class DecisionAnchorTests(unittest.TestCase):
    """Anchors in an ADR are checked, same-file ones included."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.adr = self.root / "docs/decisions/0001-x.md"
        self.adr.parent.mkdir(parents=True)
        self.addCleanup(patch.stopall)
        patch.object(check, "ROOT", str(self.root)).start()
        patch.object(check, "GUIDE", str(self.root / "guide")).start()

    def errors(self, link):
        self.adr.write_text(f"# 0001. X\n\n## Revision — 取り消し（2026-09-27）\n\nSee [it]({link}).\n")
        check._cache.clear()
        findings = check.Findings()
        check.check_anchors([str(self.adr)], findings)
        return "\n".join(findings.errors)

    def test_same_file_anchor(self):
        self.assertEqual(self.errors("#revision--取り消し2026-09-27"), "")
        self.assertIn("anchor with no matching heading", self.errors("#revision--no-such-heading"))


class IndexTests(unittest.TestCase):
    """A living shelf's README links every file on the shelf, per language."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.shelf = self.root / "docs/build"
        self.shelf.mkdir(parents=True)
        for name in ("01-a.md", "01-a.ja.md", "lite.md", "lite.ja.md"):
            (self.shelf / name).write_text("# x\n")
        (self.shelf / "README.md").write_text("[1](01-a.md#top) and [lite](lite.md)\n")
        (self.shelf / "README.ja.md").write_text("[1](01-a.ja.md) and [lite](lite.ja.md)\n")
        self.addCleanup(patch.stopall)
        patch.object(check, "ROOT", str(self.root)).start()

    def errors(self):
        check._cache.clear()
        findings = check.Findings()
        files = sorted(str(p) for p in self.shelf.glob("*.md"))
        check.check_index(files, findings)
        return "\n".join(findings.errors)

    def test_complete_index_passes(self):
        self.assertEqual(self.errors(), "")

    def test_unlisted_chapter_is_an_error_per_language(self):
        (self.shelf / "02-b.md").write_text("# x\n")
        (self.shelf / "02-b.ja.md").write_text("# x\n")
        (self.shelf / "README.ja.md").write_text("[1](01-a.ja.md) [lite](lite.ja.md) [2](02-b.md)\n")
        errors = self.errors()
        self.assertIn("docs/build/02-b.md: not linked from the shelf index docs/build/README.md", errors)
        self.assertIn("docs/build/02-b.ja.md: not linked from the shelf index docs/build/README.ja.md", errors)

    def test_missing_index_is_an_error(self):
        for gone in (("README.ja.md",), ("README.md", "README.ja.md")):
            with self.subTest(gone=gone):
                self.setUp()
                for name in gone:
                    (self.shelf / name).unlink()
                errors = self.errors()
                for name in gone:
                    self.assertIn(f"has no index docs/build/{name}", errors)
                self.assertEqual(errors.count("has no index"), len(gone))

    def test_link_inside_code_does_not_count(self):
        (self.shelf / "README.md").write_text("`[1](01-a.md)` [lite](lite.md)\n")
        self.assertIn("01-a.md: not linked", self.errors())


class NotesTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.notes = self.root / "workspace/notes"
        self.notes.mkdir(parents=True)
        self.policy = self.root / "workspace/workspace-notes.md"
        self.policy.write_text("`notes/example.md`\n")
        self.topic = self.notes / "example.md"
        self.valid = '---\nname: af-example\ndescription: "Session: [agent-fleet:peer ...] (CLI)"\nuser-invocable: false\n---\nBody\n'
        self.topic.write_text(self.valid)
        self.addCleanup(patch.stopall)
        patch.object(check, "ROOT", str(self.root)).start()
        patch.object(check, "GUIDE", str(self.root / "guide")).start()

    def errors(self):
        check._cache.clear()
        findings = check.Findings()
        check.check_notes(findings)
        return "\n".join(findings.errors)

    def test_both_index_forms_and_final_paragraph(self):
        for prefix in ("notes/", "/usr/local/share/agent-fleet/notes/"):
            with self.subTest(prefix=prefix):
                self.policy.write_text("Intro\n\nRead before work:\n`" + prefix + "example.md`")
                self.assertEqual(self.errors(), "")
                self.policy.write_text("Intro\n\nRead before work:\n`" + prefix + "missing.md`")
                self.assertIn("not in the image", self.errors())
                self.assertIn("never named", self.errors())

    def test_topic_references_are_checked(self):
        self.topic.write_text(self.valid + "\nRead:\n`notes/missing.md`\n`ref/missing.md`\n`log/private.md`")
        errors = self.errors()
        for message in ("not in the image", "names a guide page by its path -> ref/missing.md", "not shipped"):
            self.assertIn(message, errors)

    def test_guide_page_path_is_an_error_even_when_it_exists(self):
        (self.root / "guide/ref/cli").mkdir(parents=True)
        (self.root / "guide/ref/cli/af-aws-exec.md").write_text("# af-aws-exec\n")
        (self.root / "guide/ref/cli/README.ja.md").write_text("# CLI\n")
        for where in (self.topic, self.policy):
            with self.subTest(where=where.name):
                self.topic.write_text(self.valid)
                self.policy.write_text("`notes/example.md`\n")
                self.assertEqual(self.errors(), "")
                where.write_text(where.read_text() + "\nRead:\n`ref/cli/af-aws-exec.md` and `ref/cli/README.ja.md`\n")
                errors = self.errors()
                self.assertIn("give the site URL instead: https://agent-fleet.org/docs/ref/cli/af-aws-exec/", errors)
                self.assertIn("give the site URL instead: https://agent-fleet.org/docs/ja/ref/cli/", errors)

    def test_unquoted_and_repo_prefixed_paths_are_caught(self):
        for text, message in (
            ("See guide/ref/no-such-page.md first.", "names a guide page by its path -> ref/no-such-page.md"),
            ("See `guide/ref/no-such-page.md` first.", "names a guide page by its path -> ref/no-such-page.md"),
            ("See ref/no-such-page.md first.", "names a guide page by its path -> ref/no-such-page.md"),
            ("(user/a/b.md)", "names a guide page by its path -> user/a/b.md"),
            ("See docs/decisions/0132-x.md.", "not shipped -> decisions/0132-x.md"),
            ("See member/16-cloud-accounts.md.", "a shelf the guide no longer has"),
        ):
            with self.subTest(text=text):
                self.topic.write_text(self.valid + "\n" + text + "\n")
                self.assertIn(message, self.errors())

    def test_paths_that_only_contain_a_shelf_name_pass(self):
        self.topic.write_text(self.valid + (
            "\nMemories live at `af/user/x.md`; skills at ~/user/skill.md or $HOME/user/x.md.\n"
            "Read `/usr/local/share/agent-fleet/notes/example.md`, https://agent-fleet.org/docs/ref/agents/,\n"
            "the `user/` shelf, ref/README.mdx and refs/x.md.\n"
        ))
        self.assertEqual(self.errors(), "")

    def test_shipped_copy_only_in_one_fallback_paragraph(self):
        fallback = "\nOffline, the same pages are under `/usr/local/share/agent-fleet/docs` as `<page>.md`.\n"
        self.policy.write_text("`notes/example.md`\n" + fallback)
        self.topic.write_text(self.valid + fallback)
        self.assertEqual(self.errors(), "")
        self.topic.write_text(self.valid + fallback + "\nAlso grep /usr/local/share/agent-fleet/docs here.\n")
        self.assertIn("names the shipped guide again", self.errors())
        self.topic.write_text(self.valid + "\nSee /usr/local/share/agent-fleet/docs/ref/agents.md.\n")
        errors = self.errors()
        self.assertIn("names a guide page by its path in the container", errors)
        self.assertIn("https://agent-fleet.org/docs/ref/agents/", errors)

    def test_retired_shelf_is_an_error(self):
        for where in (self.topic, self.policy):
            with self.subTest(where=where.name):
                self.topic.write_text(self.valid)
                self.policy.write_text("`notes/example.md`\n")
                where.write_text(where.read_text() + "\nRead:\n`member/missing-review-probe.md`\n")
                self.assertIn("a shelf the guide no longer has -> member/missing-review-probe.md", self.errors())

    def test_frontmatter_positive_controls(self):
        for old, new, error in (
            ("af-example", "af-wrong", "name must be"),
            ('"Session: [agent-fleet:peer ...] (CLI)"', '""', "empty"),
            ('"Session: [agent-fleet:peer ...] (CLI)"', '"' + "x" * 1537 + '"', "1,536"),
            ("user-invocable: false", "user-invocable: true", "user-invocable: false"),
            ('(CLI)"', '(CLI)', "invalid frontmatter"),
            ('(CLI)"', '(CLI)"oops"', "invalid frontmatter"),
            ('(CLI)"', '(CLI)\\q"', "invalid frontmatter"),
        ):
            with self.subTest(new=new[:40]):
                self.topic.write_text(self.valid.replace(old, new))
                self.assertIn(error, self.errors())


class SiteUrlTests(unittest.TestCase):
    """Site URLs in the policy, the notes, the knowledge and Go strings resolve against guide/."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        guide = self.root / "guide"
        (guide / "user/integrations").mkdir(parents=True)
        (guide / "ref/cli").mkdir(parents=True)
        (guide / "README.md").write_text("# Guide\n")
        (guide / "README.ja.md").write_text("# ガイド\n")
        (guide / "user/integrations/aws-sso.md").write_text("# Use AWS SSO\n\n## Log in\n")
        (guide / "user/integrations/aws-sso.ja.md").write_text("# AWS SSO を使う\n\n## ログインする\n")
        (guide / "ref/cli/README.md").write_text("# CLIs\n")
        (guide / "ref/cli/af-db.md").write_text("# af-db\n")
        (guide / "_redirects.tsv").write_text(
            "member/16-cloud-accounts.md\tuser/integrations/aws-sso.md\n"
            "ref/cli/af-db.md#old-section\tuser/integrations/aws-sso.md#log-in\n"
        )
        self.policy = self.root / "workspace/workspace-notes.md"
        self.notes = self.root / "workspace/notes"
        self.notes.mkdir(parents=True)
        self.policy.write_text("")
        self.knowledge = self.root / "workspace/agent/knowledge/af-usage.md"
        self.knowledge.parent.mkdir(parents=True)
        self.knowledge.write_text("")
        self.go = self.root / "control-plane/guard.go"
        self.go.parent.mkdir(parents=True)
        self.go.write_text("package main\n")
        self.addCleanup(patch.stopall)
        patch.object(check, "ROOT", str(self.root)).start()
        patch.object(check, "GUIDE", str(guide)).start()

    def errors(self):
        check._cache.clear()
        findings = check.Findings()
        check.check_site_urls(findings)
        return "\n".join(findings.errors)

    def test_valid_urls_pass(self):
        self.policy.write_text(
            "The guide is https://agent-fleet.org/docs/ (Japanese https://agent-fleet.org/docs/ja/).\n"
            "See https://agent-fleet.org/docs/user/integrations/aws-sso/#log-in, and\n"
            "https://agent-fleet.org/docs/ref/cli/. Template: `https://agent-fleet.org/docs/<page>/`.\n"
        )
        (self.notes / "aws.md").write_text("https://agent-fleet.org/docs/ja/user/integrations/aws-sso/#ログインする\n")
        self.knowledge.write_text("正は https://agent-fleet.org/docs/ja/user/integrations/aws-sso/#%E3%83%AD%E3%82%B0%E3%82%A4%E3%83%B3%E3%81%99%E3%82%8B 。\n")
        self.go.write_text('package main\n\nconst hint = "see https://agent-fleet.org/docs/ref/cli/af-db/"\n')
        self.assertEqual(self.errors(), "")

    def test_each_defect_is_caught_in_each_place(self):
        for where in (self.policy, self.notes / "aws.md", self.knowledge, self.go):
            for url, message in (
                ("https://agent-fleet.org/docs/ref/cli/af-dbx/", "no such page in guide/"),
                ("https://agent-fleet.org/docs/ja/ref/cli/af-db/", "no such page in guide/ (looked for ref/cli/af-db.ja.md"),
                ("https://agent-fleet.org/docs/user/integrations/aws-sso/#nope", "has no heading with the id 'nope'"),
                ("https://agent-fleet.org/docs/ja/user/integrations/aws-sso/#log-in", "aws-sso.ja.md has no heading"),
                ("https://agent-fleet.org/docs/ref/cli/af-db", "trailing slash"),
                ("https://agent-fleet.org/docs/ref/cli/README/", "a route has no .md and no README"),
                ("https://agent-fleet.org/docs/ref/cli/af-db.md/", "a route has no .md and no README"),
                ("https://agent-fleet.org/docs/member/16-cloud-accounts/",
                 "moved to https://agent-fleet.org/docs/user/integrations/aws-sso/ "),
                ("https://agent-fleet.org/docs/ja/member/16-cloud-accounts/",
                 "moved to https://agent-fleet.org/docs/ja/user/integrations/aws-sso/ "),
                ("https://agent-fleet.org/docs/ref/cli/af-db/#old-section",
                 "moved to https://agent-fleet.org/docs/user/integrations/aws-sso/#log-in"),
            ):
                with self.subTest(where=where.name, url=url):
                    for other in (self.policy, self.knowledge):
                        other.write_text("")
                    for other in self.notes.iterdir():
                        other.unlink()
                    self.go.write_text("package main\n")
                    where.write_text(f"See {url} here.\n")
                    self.assertIn(message, self.errors())

    def test_repeated_headings_follow_the_sites_suffix_rule(self):
        (self.root / "guide/ref/cli/af-db.md").write_text(
            "# af-db\n\n## Example\n\n```\n## Example\n```\n\n## Example\n\n### Example\n\n# Second H1\n"
        )
        for anchor in ("example", "example-1", "example-2", "second-h1", "_top"):
            with self.subTest(anchor=anchor):
                self.policy.write_text(f"https://agent-fleet.org/docs/ref/cli/af-db/#{anchor}\n")
                self.assertEqual(self.errors(), "")
        # example-3 would need a fourth one (the fenced line is not a heading), and the
        # first H1 is the page title, whose id on the site is _top.
        for anchor in ("example-3", "af-db"):
            with self.subTest(anchor=anchor):
                self.policy.write_text(f"https://agent-fleet.org/docs/ref/cli/af-db/#{anchor}\n")
                self.assertIn(f"has no heading with the id '{anchor}'", self.errors())

    def test_goldens_and_go_tests_are_not_scanned(self):
        testdata = self.root / "workspace/agent/internal/x/testdata/calls.txt"
        testdata.parent.mkdir(parents=True)
        testdata.write_text("https://agent-fleet.org/docs/nope/\n")
        (self.root / "control-plane/guard_test.go").write_text('const u = "https://agent-fleet.org/docs/nope/"\n')
        self.assertEqual(self.errors(), "")

    def test_site_url_round_trips_the_route_rule(self):
        for page, url in (
            ("README.md", "https://agent-fleet.org/docs/"),
            ("README.ja.md", "https://agent-fleet.org/docs/ja/"),
            ("ref/cli/README.md", "https://agent-fleet.org/docs/ref/cli/"),
            ("user/integrations/aws-sso.ja.md", "https://agent-fleet.org/docs/ja/user/integrations/aws-sso/"),
        ):
            with self.subTest(page=page):
                self.assertEqual(check.site_url(page), url)
                pages, why = check.site_page(url[len("https://agent-fleet.org/docs"):])
                self.assertIsNone(why)
                self.assertIn(page, pages)


class CapsRowTests(unittest.TestCase):
    """ref/agents.md rows against the Go Caps() of each kind."""

    CAPS_STRUCT = (
        "package agents\n\ntype Caps struct {\n"
        "\tCanFork       bool // fork\n\tCanTranscript bool\n\tUsesLabel     bool\n"
        "\t// PermissionChoice doc.\n\tPermissionChoice bool\n\tCanForkAt bool\n"
        "\tManagedOnly bool\n\tManagedDefault bool\n\tMCPClient Tri\n}\n"
    )
    ROWS = (
        ("Terminal (CLI) execution", "✓", "—⁹", "✓"),
        ("Live chat mirror", "✓", "✓", "—"),
        ("Copy the conversation into a new session", "✓", "✓", "—"),
        ("Fork from a past message", "✓", "—", "—"),
        ("Choosing to skip permission prompts", "—", "✓", "—"),
        ("Receives integration (MCP) servers", "✓", "—", "—"),
        ("Starts child sessions and messages other sessions", "✓", "—", "—"),
        # Rows that rest on code other than Caps(): the rtk artifact, the image studio refusal.
        ("RTK (token savings)", "✓", "—", "—"),
        ("Bound to an image studio", "✓", "—", "—"),
    )
    STUDIO_STORE = (
        "package imagegen\n\n"
        "var studioManagedRefusal = map[string]func(kind string) string{\n"
        "\tsession.KindBeta: func(string) string { return \"no\" },\n}\n\n"
        "func StudioSessionUnsupported(kind, driver string) string {\n"
        "\tif why, ok := studioManagedRefusal[kind]; ok {\n\t\treturn why(kind)\n\t}\n\treturn \"\"\n}\n"
    )

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        agents = self.root / "workspace/agent/internal/agents"
        self.struct = agents / "agents.go"
        for kind, caps in (
            ("alpha", "CanTranscript: true, CanFork: true, CanForkAt: true, MCPClient: agents.TriYes"),
            ("beta", "ManagedOnly: true, CanTranscript: true, CanFork: true, PermissionChoice: true,"
             " MCPClient: agents.TriNo"),
        ):
            (agents / kind).mkdir(parents=True)
            (agents / kind / f"{kind}.go").write_text(
                f"package {kind}\n\nfunc (agentImpl) Caps() agents.Caps {{\n"
                f"\treturn agents.Caps{{{caps}}}\n}}\n"
            )
        self.struct.write_text(self.CAPS_STRUCT)
        (agents / "alpha" / "rtk.go").write_text("package alpha\n\nfunc ApplyRTK(on bool) {}\n")
        imagegen = self.root / "workspace/agent/internal/imagegen"
        imagegen.mkdir(parents=True)
        (imagegen / "studio_store.go").write_text(self.STUDIO_STORE)
        session = self.root / "workspace/agent/internal/session"
        session.mkdir(parents=True)
        (session / "session.go").write_text(
            'const (\n\tKindAlpha = "alpha"\n\tKindBeta = "beta"\n\tKindShell = "shell"\n)\n'
        )
        self.table = self.root / "guide/ref/agents.md"
        self.table.parent.mkdir(parents=True)
        self.write_table(self.ROWS)
        self.addCleanup(patch.stopall)
        patch.object(check, "ROOT", str(self.root)).start()
        patch.object(check, "GUIDE", str(self.root / "guide")).start()

    def write_table(self, rows):
        lines = ["| Capability | alpha | beta | shell |", "|---|:--:|:--:|:--:|"]
        lines += ["| " + " | ".join(r) + " |" for r in rows]
        self.table.write_text("\n".join(lines) + "\n")

    def errors(self):
        check._cache.clear()
        findings = check.Findings()
        check.check_ref(findings)
        return "\n".join(findings.errors)

    def test_matching_table_passes(self):
        self.assertEqual(self.errors(), "")

    def test_caps_are_checked_when_the_kind_is_declared(self):
        package = self.root / "workspace/agent/internal/agents/gamma"
        package.mkdir()
        (package / "gamma.go").write_text(
            "package gamma\n\nfunc (agentImpl) Caps() agents.Caps {\n"
            "\treturn agents.Caps{CanTranscript: true}\n}\n"
        )
        self.assertEqual(self.errors(), "")

        session = self.root / "workspace/agent/internal/session/session.go"
        session.write_text(session.read_text() + '\nconst (\n\tKindGamma = "gamma"\n)\n')
        self.assertIn("'Live chat mirror' disagrees", self.errors())
        self.assertIn("'Bound to an image studio' disagrees", self.errors())

    def test_every_mapped_row_catches_a_flipped_cell(self):
        for i, (label, *_cells) in enumerate(self.ROWS):
            for col in (1, 2, 3):
                with self.subTest(row=label, col=col):
                    rows = [list(r) for r in self.ROWS]
                    rows[i][col] = "—" if rows[i][col].startswith("✓") else "✓"
                    self.write_table(rows)
                    self.assertIn(f"'{label}' disagrees", self.errors())

    def test_rtk_follows_the_artifact_in_code(self):
        # beta gains an rtk artifact (a hook command constant, as claude has): its cell must flip.
        (self.root / "workspace/agent/internal/agents/beta/rtk.go").write_text(
            'package beta\n\nconst rtkHookCommand = "rtk hook beta"\n'
        )
        self.assertIn("'RTK (token savings)' disagrees", self.errors())

    def test_studio_follows_the_refusal_in_code(self):
        # beta is ManagedOnly: refusing its Managed mode leaves it no route, so it is not
        # ticked. Dropping the refusal must therefore demand a tick; a refused kind that has
        # a Terminal route (alpha) stays ticked.
        store = self.root / "workspace/agent/internal/imagegen/studio_store.go"
        store.write_text(self.STUDIO_STORE.replace("KindBeta", "KindAlpha"))
        self.assertIn("'Bound to an image studio' disagrees", self.errors())
        self.write_table([r if r[0] != "Bound to an image studio" else (r[0], "✓", "✓", "—") for r in self.ROWS])
        self.assertEqual(self.errors(), "")

    def test_studio_reader_refuses_shapes_it_cannot_read(self):
        store = self.root / "workspace/agent/internal/imagegen/studio_store.go"
        self.assertEqual(self.errors(), "")
        # Even with a "corrected" table, a shape the reader cannot interpret is an error,
        # never a quiet approval.
        self.write_table([r if r[0] != "Bound to an image studio" else (r[0], "✓", "✓", "—") for r in self.ROWS])
        self.assertIn("disagrees", self.errors())
        for old, new in (
            ("session.KindBeta:", "session.KindNope:"),   # unknown constant
            ("session.KindBeta:", '"beta":'),             # literal
            ("session.KindBeta:", "kindOf(x):"),          # expression
            ("studioManagedRefusal[kind]", "other[kind]"),  # the function ignores the table
        ):
            with self.subTest(new=new):
                store.write_text(self.STUDIO_STORE.replace(old, new))
                self.assertIn("cannot be checked", self.errors())

    def test_derived_row_with_unreadable_source_is_an_error(self):
        (self.root / "workspace/agent/internal/imagegen/studio_store.go").unlink()
        self.assertIn("cannot be checked", self.errors())

    def test_missing_row_is_an_error(self):
        self.write_table(self.ROWS[1:])
        self.assertIn("row not found -> 'Terminal (CLI) execution'", self.errors())

    def test_unmapped_caps_field_is_an_error(self):
        self.struct.write_text(self.CAPS_STRUCT.replace("\tManagedOnly bool\n", "\tManagedOnly bool\n\tCanSing bool\n"))
        self.assertIn("field CanSing is neither mapped", self.errors())

    def test_unmapped_tri_field_is_an_error(self):
        self.struct.write_text(self.CAPS_STRUCT.replace("\tMCPClient Tri\n", "\tMCPClient Tri\n\tCanSing Tri\n"))
        self.assertIn("field CanSing is neither mapped", self.errors())

    def write_beta_mcp(self, value):
        """Rewrite beta's Caps() with MCPClient set to value ("" = left out)."""
        caps = "ManagedOnly: true, CanTranscript: true, CanFork: true, PermissionChoice: true"
        if value:
            caps += f", MCPClient: {value}"
        (self.root / "workspace/agent/internal/agents/beta/beta.go").write_text(
            f"package beta\n\nfunc (agentImpl) Caps() agents.Caps {{\n\treturn agents.Caps{{{caps}}}\n}}\n"
        )

    def test_tri_field_counts_only_yes(self):
        # no, unverified and unset all read as "not marked"; only TriYes is a ✓.
        for value in ("agents.TriNo", "agents.TriUnverified", ""):
            with self.subTest(value=value):
                self.write_beta_mcp(value)
                self.assertEqual(self.errors(), "")
        self.write_beta_mcp("agents.TriYes")
        self.assertIn("'Receives integration (MCP) servers' disagrees", self.errors())

    def test_tri_prefix_is_not_yes(self):
        # A longer constant that merely starts with TriYes must not count as yes.
        self.write_beta_mcp("agents.TriYesButNotMeasured")
        self.assertEqual(self.errors(), "")

    def test_real_struct_fields_are_all_accounted_for(self):
        patch.stopall()
        fields = check.source_caps_fields()
        self.assertIn("ManagedOnly", fields)
        self.assertIn("MCPClient", fields)
        mapped = {field for _, field, _ in check.CAPS_ROWS} | set(check.CAPS_UNMAPPED)
        self.assertEqual(sorted(set(fields) - mapped), [])


class AnchorTests(unittest.TestCase):
    """#fragment links against the heading ids GitHub renders for docs/."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.shelf = self.root / "docs/build"
        self.shelf.mkdir(parents=True)
        self.addCleanup(patch.stopall)
        patch.object(check, "ROOT", str(self.root)).start()
        patch.object(check, "GUIDE", str(self.root / "guide")).start()

    def errors(self, heading, link):
        target = self.shelf / "02-target.md"
        target.write_text(f"# Target\n\n{heading}\n\nBody\n")
        source = self.shelf / "01-source.md"
        source.write_text(f"See [it]({link}).\n")
        check._cache.clear()
        findings = check.Findings()
        check.check_anchors([str(source), str(target)], findings)
        return "\n".join(findings.errors)

    def test_inline_code_in_a_heading_keeps_its_text(self):
        heading = "## 2.2 Where things live (`console/src/`)"
        self.assertEqual(self.errors(heading, "02-target.md#22-where-things-live-consolesrc"), "")
        self.assertIn("anchor with no matching heading", self.errors(heading, "02-target.md#22-where-things-live-"))

    def test_heading_inside_a_fence_is_not_a_heading(self):
        for heading in ("```sh\n# not a heading\n```", "~~~markdown\n# `not a heading`\n~~~"):
            with self.subTest(heading=heading):
                self.assertIn("anchor with no matching heading", self.errors(heading, "02-target.md#not-a-heading"))

    def test_triple_backtick_code_span_is_not_a_fence(self):
        self.assertEqual(self.errors("## Syntax ```target```", "02-target.md#syntax-target"), "")

    def test_code_span_content_is_literal(self):
        heading = "## Syntax `[label](target)`"
        self.assertEqual(self.errors(heading, "02-target.md#syntax-labeltarget"), "")
        self.assertIn("anchor with no matching heading", self.errors(heading, "02-target.md#syntax-label"))


class RootDocTests(unittest.TestCase):
    """The repository root's *.md files get the link and anchor checks."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        (self.root / "docs/build").mkdir(parents=True)
        (self.root / "docs/build/07-security.md").write_text("# 07. Security\n\n## 7.1 Threat model\n")
        self.addCleanup(patch.stopall)
        patch.object(check, "ROOT", str(self.root)).start()
        patch.object(check, "GUIDE", str(self.root / "guide")).start()

    def errors(self, link):
        source = self.root / "SECURITY.md"
        source.write_text(f"# Security Policy\n\nSee [it]({link}).\n")
        check._cache.clear()
        findings = check.Findings()
        files = check.root_docs()
        check.check_links(files, findings)
        check.check_anchors(files, findings)
        return "\n".join(findings.errors)

    def test_root_docs_lists_only_the_root(self):
        (self.root / "SECURITY.md").write_text("# Security Policy\n")
        self.assertEqual([Path(p).name for p in check.root_docs()], ["SECURITY.md"])

    def test_anchor_is_checked(self):
        self.assertEqual(self.errors("docs/build/07-security.md#71-threat-model"), "")
        self.assertIn("anchor with no matching heading", self.errors("docs/build/07-security.md#72-isolation"))

    def test_link_is_checked(self):
        self.assertIn("broken link", self.errors("docs/build/08-missing.md"))

    def test_link_into_guide_uses_the_github_id(self):
        # The Console gives this heading `a-b`; GitHub, where a root file is read, `a--b`.
        (self.root / "guide/ref").mkdir(parents=True)
        (self.root / "guide/ref/probe.md").write_text("# Probe\n\n## A — B\n")
        self.assertEqual(self.errors("guide/ref/probe.md#a--b"), "")
        self.assertIn("does not match the id GitHub assigns", self.errors("guide/ref/probe.md#a-b"))


class SettingTabsTests(unittest.TestCase):
    """ref/settings*.md rows against the Console's per-domain tab labels."""

    SETTINGS = (
        "export const settings = {\n"
        '  "set.tab_display": "Displ\\u0061y",\n'
        "  'set.tab_keys': 'Key\\'s',\n"
        "  \"set.tab_tts\": `Read aloud`,\n"
        '  // "set.tab_ghost": "Ghost" in a line comment\n'
        '  /* "set.tab_ghost": "Ghost" in a block comment */\n'
        "  \"set.help\": 'Example: \"set.tab_ghost\": \"Ghost\"',\n"
        '  "set.link": "https://example.com/a//b", // trailing comment\n'
        '  "set.tabs_title": "Not a tab",\n'
        "};\n"
    )
    ROWS = ["Display", "Key's", "Read aloud", "Engine access"]

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.locales = self.root / "console/src/lib/i18n/locales"
        for locale in ("en", "ja"):
            (self.locales / locale).mkdir(parents=True)
            # The composition file holds no key, as in the real tree.
            (self.locales / f"{locale}.ts").write_text(f"export const {locale} = {{ ...settings }};\n")
            (self.locales / locale / "settings.ts").write_text(self.SETTINGS)
            (self.locales / locale / "admin.ts").write_text(
                'export const admin = {\n  "tenant.tab_engine_access":\n    "Engine access",\n};\n'
            )
        self.ref = self.root / "guide/ref"
        self.ref.mkdir(parents=True)
        self.write_rows(self.ROWS)
        self.addCleanup(patch.stopall)
        patch.object(check, "ROOT", str(self.root)).start()
        patch.object(check, "GUIDE", str(self.root / "guide")).start()

    def write_rows(self, rows):
        for name in ("settings.md", "settings.ja.md"):
            table = ["| Tab | Configures |", "|---|---|"] + [f"| {r} | x |" for r in rows]
            (self.ref / name).write_text("\n".join(table) + "\n")

    def errors(self):
        check._cache.clear()
        findings = check.Findings()
        check.check_ref(findings)
        return "\n".join(findings.errors)

    def test_reads_only_real_tab_entries_and_decodes_them(self):
        check._cache.clear()
        tabs, problems = check.source_setting_tabs("en")
        self.assertEqual(
            tabs,
            {
                "set.tab_display": "Display",
                "set.tab_keys": "Key's",
                "set.tab_tts": "Read aloud",
                "tenant.tab_engine_access": "Engine access",
            },
        )
        self.assertEqual(problems, [])
        self.assertEqual(self.errors(), "")

    def test_url_in_a_value_survives(self):
        values = [v for k, v, _ in check.ts_tokens(self.SETTINGS) if k == "str"]
        self.assertIn("https://example.com/a//b", values)
        self.assertNotIn("set.tab_ghost", values)

    def test_unreadable_tab_value_is_an_error_with_its_place(self):
        (self.locales / "en" / "admin.ts").write_text(
            "export const admin = {\n"
            '  "tenant.tab_engine_access": `Engine ${x}`,\n'
            '  "tenant.tab_cost": COST_LABEL,\n'
            '  "tenant.note": `fine ${x}`,\n'
            '  "tenant.tab_members": "Members" + " list",\n'
            '  "tenant.tab_audit": "Audit" ? "Actual" : "Other",\n'
            '  "tenant.tab_usage": "Usage"}\n'
        )
        out = self.errors()
        self.assertIn("locales/en/admin.ts:2: 'tenant.tab_engine_access' is not a plain string", out)
        self.assertIn("locales/en/admin.ts:3: 'tenant.tab_cost' is not a plain string", out)
        self.assertIn("locales/en/admin.ts:5: 'tenant.tab_members' is not a plain string", out)
        self.assertIn("locales/en/admin.ts:6: 'tenant.tab_audit' is not a plain string", out)
        self.assertNotIn("tenant.note", out)
        check._cache.clear()
        tabs, _ = check.source_setting_tabs("en")
        self.assertNotIn("tenant.tab_members", tabs)
        self.assertNotIn("tenant.tab_audit", tabs)
        # A literal closed by `}` with no trailing comma is still a plain value.
        self.assertEqual(tabs["tenant.tab_usage"], "Usage")

    def test_missing_row_is_an_error(self):
        self.write_rows(self.ROWS[:-1])
        self.assertIn("missing from the table -> Engine access", self.errors())

    def test_no_labels_is_an_error_not_a_skip(self):
        for f in (self.locales / "en").iterdir():
            f.unlink()
        out = self.errors()
        self.assertIn("locales/en/: no settings tab labels", out)
        self.assertIn("so ref/settings.md cannot be checked", out)
        self.assertNotIn("locales/ja/", out)

    def test_missing_locale_dir_is_an_error(self):
        for f in (self.locales / "ja").iterdir():
            f.unlink()
        (self.locales / "ja").rmdir()
        self.assertIn("locales/ja/: no settings tab labels", self.errors())


def rail_tab_keys(path):
    """The i18n keys of the `[section, key]` items in a settings rail source."""
    toks = check.ts_tokens(Path(path).read_text())
    keys = set()
    for i in range(len(toks) - 4):
        shape = [t[:2] if t[0] == "punct" else (t[0],) for t in toks[i : i + 5]]
        if shape == [("punct", "["), ("str",), ("punct", ","), ("str",), ("punct", "]")]:
            # Key last in the rail's groups, first in the connections' `[label, search words]`.
            keys |= {toks[j][1] for j in (i + 1, i + 3) if check.SETTING_TAB_KEY_RE.fullmatch(toks[j][1])}
    return keys


class RealSettingTabsTests(unittest.TestCase):
    """The real catalogue against the items the two settings rails define."""

    RAILS = (
        "console/src/features/settings/SettingsScreen.tsx",
        "console/src/features/settings/items/connections.ts",
        "console/src/features/settings/tenant/tenantScope.tsx",
    )

    def test_rail_reader_accepts_either_quote_and_skips_comments(self):
        with tempfile.TemporaryDirectory() as tmp:
            src = Path(tmp, "rail.tsx")
            src.write_text(
                "const a = [\n  ['display', 'set.tab_display'],\n  [\"keys\", \"set.tab_keys\"],\n"
                '  // ["ghost", "set.tab_ghost"],\n  tr("set.tab_other"),\n];\n'
            )
            self.assertEqual(rail_tab_keys(src), {"set.tab_display", "set.tab_keys"})

    def test_catalogue_matches_the_rail_items(self):
        # A non-tab key the parser picks up, or a tab it misses, breaks the equality. So does
        # a rail whose items move out of `[section, key]` literals in these files (a
        # constant, another module): then extend rail_tab_keys, do not pin a key list.
        used = set()
        for rail in self.RAILS:
            keys = rail_tab_keys(Path(check.ROOT, rail))
            self.assertTrue(keys, f"{rail}: no [section, key] rail items found; the rail moved")
            used |= keys
        for locale in ("en", "ja"):
            with self.subTest(locale=locale):
                tabs, problems = check.source_setting_tabs(locale)
                self.assertEqual(problems, [])
                self.assertEqual(set(tabs), used)


class SettingsPagesTests(unittest.TestCase):
    """Every personal settings tab row in ref/settings points at a page under user/."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.ref = Path(self.tmp.name, "guide/ref")
        self.ref.mkdir(parents=True)
        self.addCleanup(patch.stopall)
        patch.object(check, "GUIDE", str(Path(self.tmp.name, "guide"))).start()

    def write(self, en_rows, ja_rows):
        for name, head, rows in (("settings.md", "Page", en_rows), ("settings.ja.md", "説明のページ", ja_rows)):
            table = ["| Group | Tabs |", "|---|---|", "| Personal | Display |", "",
                     f"| Tab | Configures | {head} |", "|---|---|---|"] + [f"| {t} | x | {p} |" for t, p in rows]
            (self.ref / name).write_text("\n".join(table) + "\n")

    def errors(self):
        check._cache.clear()
        findings = check.Findings()
        check.check_settings(findings)
        return "\n".join(findings.errors)

    def test_rows_that_point_at_user_pages_pass(self):
        self.write([("Display", "[a](../user/settings/display.md)")], [("表示", "[a](../user/settings/display.ja.md)")])
        self.assertEqual(self.errors(), "")

    def test_a_row_without_a_user_page_is_named(self):
        self.write([("Display", "none")], [("表示", "[a](../user/settings/display.ja.md)")])
        self.assertIn("tab 'Display' does not point at a page under user/", self.errors())

    def test_a_row_in_one_language_only_is_caught(self):
        self.write([("Display", "[a](../user/a.md)"), ("Keyboard", "[b](../user/b.md)")], [("表示", "[a](../user/a.ja.md)")])
        self.assertIn("differs from the translation", self.errors())

    def test_a_row_without_the_page_cell_is_counted_and_named(self):
        self.write([("Display", "[a](../user/a.md)")], [("表示", "[a](../user/a.ja.md)")])
        en = self.ref / "settings.md"
        en.write_text(en.read_text() + "| Keyboard | x |\n")
        out = self.errors()
        self.assertIn("tab 'Keyboard' does not point at a page under user/", out)
        self.assertIn("differs from the translation", out)

    def test_a_missing_page_column_is_an_error_not_a_skip(self):
        (self.ref / "settings.md").write_text("| Tab | Configures |\n|---|---|\n| Display | x |\n")
        (self.ref / "settings.ja.md").write_text("| タブ | 決めるもの |\n|---|---|\n| 表示 | x |\n")
        self.assertIn("cannot read the personal settings tab table", self.errors())


class LabelTests(unittest.TestCase):
    """A quoted bold label must exist in the Console catalogue of the same language."""

    EN = (
        "// comment: \"Ghost label\" is only in a comment\n"
        "export const x = {\n"
        "  \"a.stop\": \"Stop\",\n"
        "  \"a.fast\": \"Fast-forward from {ref}\",\n"
        "  \"a.long\":\n"
        "    \"Tidy every stopped session (archived ones can be restored)\",\n"
        "  \"a.any\": \"{count}\",\n"
        "  \"a.from\": \"From {name}\",\n"
        "  \"a.new\": \"New chat\",\n"
        "  /* \"a.dead\": \"Dead label\", */\n"
        "};\n"
    )
    JA = "export const x = {\n  \"a.stop\": \"停止する\",\n  \"a.sel\": \"選択（{count} 件）\",\n};\n"

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        loc = self.root / "console/src/lib/i18n/locales"
        (loc / "en").mkdir(parents=True)
        (loc / "ja").mkdir(parents=True)
        (loc / "en/a.ts").write_text(self.EN)
        (loc / "ja/a.ts").write_text(self.JA)
        self.shelf_dir = self.root / "guide/user"
        self.shelf_dir.mkdir(parents=True)
        self.addCleanup(patch.stopall)
        patch.object(check, "ROOT", str(self.root)).start()
        patch.object(check, "LOCALES", str(loc)).start()
        patch.object(check, "LABEL_ALLOWLIST", str(self.root / "allow.txt")).start()

    def errors(self, en="", ja=""):
        (self.shelf_dir / "01-a.md").write_text(en)
        (self.shelf_dir / "01-a.ja.md").write_text(ja)
        check._cache.clear()
        findings = check.Findings()
        check.check_labels(sorted(str(p) for p in self.shelf_dir.glob("*.md")), findings)
        return "\n".join(findings.errors)

    def test_known_labels_pass(self):
        self.assertEqual(
            self.errors(
                en=(
                    'Press **"Stop"**, then **"+ New chat"** or **"Fast-forward from origin/develop"**.\n'
                    'Also **"Tidy every stopped session"** and **"Stop" → "New chat"**.\n'
                    'Wrapped **"Tidy every\nstopped session"** too.\n'
                ),
                ja="「**停止する**」と「**選択（3 件）**」と「**選択**」。\n",
            ),
            "",
        )

    def test_stale_label_is_an_error_per_language(self):
        out = self.errors(en='Press **"Halt"**.\n', ja="「**止める**」を押す。\n")
        self.assertIn("01-a.md:1: bold label '\"Halt\"'", out)
        self.assertIn("01-a.ja.md:1: bold label '止める'", out)

    def test_a_label_is_checked_against_its_own_language(self):
        self.assertIn("停止する", self.errors(en='**"停止する"**\n'))
        self.assertIn("Stop", self.errors(ja="「**Stop**」\n"))

    def test_plain_bold_is_emphasis(self):
        self.assertEqual(self.errors(en="This is **not a label** at all.\n"), "")

    def test_code_and_front_matter_are_skipped(self):
        body = '---\naudience: "**\\"Nope\\"**"\n---\n`**"Nope"**`\n```\n**"Nope"**\n```\n'
        self.assertEqual(self.errors(en=body), "")

    def test_comment_and_dead_catalogue_entries_are_not_labels(self):
        self.assertIn("Ghost label", self.errors(en='**"Ghost label"**\n'))
        self.assertIn("Dead label", self.errors(en='**"Dead label"**\n'))

    def test_a_bare_placeholder_value_accepts_nothing(self):
        # "{count}" and "From {name}" would otherwise match any label or any "From ..." text.
        self.assertIn("Whatever", self.errors(en='**"Whatever"**\n'))
        self.assertIn("From the boss", self.errors(en='**"From the boss"**\n'))
        self.assertEqual(self.errors(en='**"From <name>"**\n'), "")

    def test_shapes_with_nothing_fixed_are_skipped(self):
        self.assertEqual(self.errors(en='**"+N"** and **"≈$X"**\n'), "")

    def test_allowlist_exempts_one_file_and_text(self):
        Path(check.LABEL_ALLOWLIST).write_text("# why\nguide/user/01-a.md: Halt\n")
        self.assertEqual(self.errors(en='**"Halt"**\n'), "")
        self.assertIn("Halt", self.errors(en='**"Halt"**\n', ja="「**Halt**」\n"))

    def test_unreadable_catalogue_is_an_error_not_a_skip(self):
        (Path(check.LOCALES) / "en/a.ts").unlink()
        self.assertIn("no strings could be read", self.errors(en='**"Stop"**\n'))

    def test_a_quote_may_shorten_a_label_but_not_cut_a_word(self):
        self.assertEqual(self.errors(en='**"Tidy every stopped"**\n'), "")
        self.assertIn("Tidy ev", self.errors(en='**"Tidy ev"**\n'))
        self.assertIn("Ne", self.errors(en='**"Ne"**\n'))

    def test_real_catalogue_rejects_a_stale_label_a_loose_pattern_would_accept(self):
        patch.stopall()
        check._cache.clear()
        cat = check.LabelCatalogue("en")
        for stale in ("Delete the safe ones", "Credential", "St", "For", "From the boss"):
            with self.subTest(stale=stale):
                self.assertFalse(check.known_label(cat, stale))
        for fine in ("Credentials", "Delete all safe", "Tidy every stopped session", "Tidy every stopped"):
            with self.subTest(fine=fine):
                self.assertTrue(check.known_label(cat, fine))

    def test_real_guide_has_no_stale_label(self):
        patch.stopall()
        check._cache.clear()
        findings = check.Findings()
        check.check_labels(check.all_docs(), findings)
        self.assertEqual(findings.errors, [])


class SizeAndHeaderTests(unittest.TestCase):
    """The chapter budget warns and never errors; `updated` is no longer a required key."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.shelf = self.root / "guide/user"
        self.shelf.mkdir(parents=True)
        self.addCleanup(patch.stopall)
        patch.object(check, "ROOT", str(self.root)).start()

    def size(self, lines, name="01-a.md"):
        path = self.shelf / name
        path.write_text("x\n" * lines)
        check._cache.clear()
        findings = check.Findings()
        check.check_size([str(path)], findings)
        return findings

    def test_over_budget_warns_only(self):
        findings = self.size(check.CHAPTER_LINE_BUDGET + 1)
        self.assertEqual(findings.errors, [])
        self.assertEqual(len(findings.warns), 1)
        self.assertIn("chapter budget", findings.warns[0])

    def test_at_budget_and_shelf_readme_are_quiet(self):
        self.assertEqual(self.size(check.CHAPTER_LINE_BUDGET).warns, [])
        self.assertEqual(self.size(check.CHAPTER_LINE_BUDGET + 50, "README.md").warns, [])

    def test_strict_run_stays_green_on_a_budget_warning(self):
        # --strict promotes only what a check opts in to; the budget is not one of them.
        (self.shelf / "README.md").write_text('---\naudience: "a"\nsource_of_truth: "b"\n---\n# T\n')
        (self.shelf / "01-a.md").write_text('---\naudience: "a"\n---\n' + "x\n" * 700)
        check._cache.clear()
        with patch.object(sys, "argv", ["docs-check", "--strict", "--only", "size"]), \
                patch.object(check, "all_docs", lambda: [str(self.shelf / "01-a.md")]), \
                patch("builtins.print") as out:
            self.assertEqual(check.main(), 0)
        self.assertIn("chapter budget", str(out.call_args_list))

    def header(self, front, target="01-a.md", newline=None):
        for name in ("README.md", "01-a.md"):
            with open(self.shelf / name, "w", newline=newline) as fh:
                fh.write(front + "\n# T\n")
        check._cache.clear()
        findings = check.Findings()
        check.check_header([str(self.shelf / target)], findings, False)
        return "\n".join(findings.errors)

    def test_header_needs_audience_and_source_only(self):
        self.assertEqual(self.header('---\naudience: "a"\nsource_of_truth: "b"\n---\n'), "")
        self.assertIn("no source_of_truth", self.header('---\naudience: "a"\n---\n'))

    def test_search_keywords_is_optional_but_must_be_quoted_and_non_empty(self):
        base = 'audience: "a"\nsource_of_truth: "b"\n'
        self.assertEqual(self.header(f'---\n{base}search_keywords: "worktree, ワークツリー"\n---\n'), "")
        self.assertIn("double-quoted", self.header(f'---\n{base}search_keywords: worktree\n---\n'))
        self.assertIn("is empty", self.header(f'---\n{base}search_keywords: " , "\n---\n'))

    def test_search_keywords_rejects_lines_the_key_regex_would_misread(self):
        base = 'audience: "a"\nsource_of_truth: "b"\n'
        for bad in (
            '  search_keywords: worktree',
            '  search_keywords: "worktree"',
            'search_keywords:\n  "worktree"',
            'search_keywords: "worktree" "bad"',
            "search_keywords: 'worktree'",
            'search_keywords: "worktree\\q"',
            'search_keywords: "worktree\\"',
        ):
            self.assertIn("column 0", self.header(f'---\n{base}{bad}\n---\n'), bad)
        good = f'---\n{base}search_keywords: "a, b"\n---\n'
        bad = f'---\n{base}search_keywords: a\n---\n'
        self.assertEqual(self.header(good, target="README.md"), "")
        self.assertIn("column 0", self.header(bad, target="README.md"))
        self.assertEqual(self.header(good.replace("\n", "\r\n"), newline=""), "")
        self.assertIn("column 0", self.header(bad.replace("\n", "\r\n"), newline=""))
        self.assertIn(
            "more than once",
            self.header(f'---\n{base}search_keywords: "a"\nsearch_keywords: wrong\n---\n'),
        )


class TableTests(unittest.TestCase):
    """A blank line between two table rows splits the table."""

    def errors(self, body):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "page.md"
            path.write_text(body)
            findings = check.Findings()
            with patch.object(check, "ROOT", tmp), patch.object(check, "CLOSURE_EXEMPT", {}):
                check.check_tables([str(path)], findings)
            return "\n".join(findings.errors)

    def test_blank_line_between_rows(self):
        self.assertIn("page.md:4: blank line inside a table", self.errors("| a |\n|---|\n| 1 |\n\n| 2 |\n"))

    def test_two_tables(self):
        self.assertEqual(self.errors("| a |\n|---|\n| 1 |\n\n| b |\n|---|\n| 2 |\n"), "")

    def test_code_fence(self):
        self.assertEqual(self.errors("```\n| 1 |\n\n| 2 |\n```\n"), "")


class TaskPageVocabTests(unittest.TestCase):
    """Slang on a task page is an error; on an old chapter it stays a warning."""

    def run_vocab(self, rel_path):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / rel_path
            path.parent.mkdir(parents=True)
            path.write_text("トークンが届く道具\n")
            findings = check.Findings()
            with patch.object(check, "GUIDE", tmp), patch.object(check, "ROOT", str(Path(tmp).parent)), \
                    patch.object(check, "rel", lambda p: "guide/" + os.path.relpath(p, tmp)):
                check.check_vocab([str(path)], findings, strict=False)
            return findings

    def test_task_page_errors_old_chapter_warns(self):
        task = self.run_vocab("user/a.ja.md")
        self.assertTrue(any("道具" in e for e in task.errors), task.errors + task.warns)
        old = self.run_vocab("admin/a.ja.md")
        self.assertEqual(old.errors, [])
        self.assertTrue(any("道具" in w for w in old.warns))


class DecidedTermsVocabTests(unittest.TestCase):
    """The words the guide-wide term pass replaced are refused on a task page, and the
    lookbehind keeps 施錠 legal."""

    def run_vocab(self, body):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "user/a.ja.md"
            path.parent.mkdir(parents=True)
            path.write_text(body)
            findings = check.Findings()
            with patch.object(check, "GUIDE", tmp), patch.object(check, "ROOT", str(Path(tmp).parent)), \
                    patch.object(check, "rel", lambda p: "guide/" + os.path.relpath(p, tmp)):
                check.check_vocab([str(path)], findings, strict=False)
            return findings

    def test_replaced_words_are_errors(self):
        for word in ("待ち行列", "錠を掛ける", "試走", "封じる", "身元", "プールを建てる", "イメージを焼く"):
            with self.subTest(word=word):
                f = self.run_vocab(f"ここで{word}ことがあります。\n")
                self.assertTrue(f.errors, word)

    def test_new_words_and_shijo_pass(self):
        f = self.run_vocab("キューにロックを掛け、施錠した扉の前でプールを構築します。\n")
        self.assertEqual(f.errors, [])


class UntestedNoteTests(unittest.TestCase):
    """A planted "not yet verified" or release-status sentence is an error; product terms pass."""

    def run_vocab(self, rel_path, body):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / rel_path
            path.parent.mkdir(parents=True)
            path.write_text(body)
            findings = check.Findings()
            with patch.object(check, "GUIDE", tmp), patch.object(check, "ROOT", str(Path(tmp).parent)), \
                    patch.object(check, "rel", lambda p: "guide/" + os.path.relpath(p, tmp)):
                check.check_vocab([str(path)], findings, strict=False)
            return findings

    def test_planted_violations_are_caught(self):
        for body in ("| cursor | ✓ | — (not yet verified) |\n",
                     "This has not been confirmed for every project.\n",
                     "Not verified that it fits.\n",
                     "The fix is on main but not yet released.\n",
                     "まだリリースされていません。\n", "This path is untested on real infrastructure.\n",
                     "Not offered until the read has been verified.\n", "本物の断りでの確認はまだです。\n",
                     "この経路は、実機ではまだ試していません。\n"):
            with self.subTest(body=body):
                f = self.run_vocab("operate/a.md", body)
                self.assertTrue(any("open work belongs in an issue" in e for e in f.errors), f.errors)

    def test_product_terms_pass(self):
        for body in ("The app name is marked (unverified).\n", "The chip says reset not confirmed.\n",
                     "| `unverified` | Something could not be checked |\n", "プロファイルの印がない、確認がまだ、SSO が必要\n",
                     "Not yet supported on Managed.\n", "\u78ba\u304b\u3081\u3066\u3044\u307e\u305b\u3093\n"):
            with self.subTest(body=body):
                f = self.run_vocab("operate/a.md", body)
                self.assertEqual(f.errors, [])


class OwnMemoryVocabTests(unittest.TestCase):
    """The old names for an agent's own memory: error on a task page, warning on an old chapter,
    and the glossary, which names them on purpose, is exempt."""

    def run_vocab(self, rel_path, body):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / rel_path
            path.parent.mkdir(parents=True)
            path.write_text(body)
            findings = check.Findings()
            with patch.object(check, "GUIDE", tmp), patch.object(check, "ROOT", str(Path(tmp).parent)), \
                    patch.object(check, "rel", lambda p: "guide/" + os.path.relpath(p, tmp)):
                check.check_vocab([str(path)], findings, strict=False)
            return findings

    def test_task_page_errors_old_chapter_warns(self):
        for body, word in (("ネイティブメモリを切る\n", "ネイティブメモリ"), ("自前のメモリを使う\n", "自前のメモリ"),
                           ("Switch native memory back on\n", "native memory"),
                           ("a Native-memory setting\n", "Native-memory")):
            with self.subTest(word=word):
                task = self.run_vocab("user/memory/a.md", body)
                self.assertTrue(any(word in e for e in task.errors), task.errors + task.warns)
                old = self.run_vocab("admin/a.md", body)
                self.assertEqual(old.errors, [])
                self.assertTrue(any(word in w for w in old.warns), old.warns)

    def test_glossary_is_exempt(self):
        for name in check.OWN_MEMORY_EXEMPT:
            with self.subTest(name=name):
                f = self.run_vocab(name, "| エージェント自身のメモリ | native memory | 「ネイティブメモリ」「自前のメモリ」と書かない |\n")
                self.assertEqual(f.errors + f.warns, [])

    def test_the_term_itself_passes(self):
        f = self.run_vocab("user/memory/a.md", "エージェント自身のメモリ、Claude Code's own memory, nativeMemory flag\n")
        self.assertEqual(f.errors + f.warns, [])


class HistoryTests(unittest.TestCase):
    """A task page carries no ADR numbers, journal paths, issue numbers or dates."""

    def errors(self, rel_path, body):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / rel_path
            path.parent.mkdir(parents=True)
            path.write_text(body)
            findings = check.Findings()
            with patch.object(check, "GUIDE", tmp), patch.object(check, "ROOT", tmp):
                check.check_history([str(path)], findings)
            return "\n".join(findings.errors)

    def test_each_kind_is_caught(self):
        for text, what in (("(ADR 0128)", "an ADR number"), ("see docs/log/x.md", "a path into docs/"),
                           ("fixed in #3463", "an issue number"), ("measured on 2026-11-06", "a date")):
            self.assertIn(what, self.errors("user/a.md", text + "\n"))

    def test_title_preamble_and_parenthesis(self):
        self.assertIn("preamble", self.errors("user/a.ja.md", "# 社内の別のホストにログインする\n"))
        self.assertIn("parenthesis", self.errors("user/a.ja.md", "# 別ホストに入る（SSM）\n"))
        self.assertEqual(self.errors("user/a.ja.md", "# SSM で EC2 にログインする\n"), "")

    def test_code_anchors_and_old_chapters_are_left_alone(self):
        body = "`2026-11-06`\n```\nADR 0128\n```\n[x](#section-123)\n"
        self.assertEqual(self.errors("ref/cli/a.md", body), "")
        self.assertEqual(self.errors("admin/a.md", "(ADR 0128)\n"), "")


if __name__ == "__main__":
    unittest.main()


class RedirectTests(unittest.TestCase):
    """guide/_redirects.tsv rows are valid, and nothing still points at an old path."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.guide = self.root / "guide"
        for rel, body in {
            "user/files/terminal.md": "# Use the terminal\n\n## Copy and paste\n",
            "user/files/terminal.ja.md": "# ターミナルを使う\n\n## コピーと貼り付け\n",
            "user/README.md": "# Using\n\nSee [the terminal](08-terminal.md#copy-and-paste).\n",
            "user/README.ja.md": "# 使う\n\n[ターミナル](files/terminal.ja.md)\n",
        }.items():
            (self.guide / rel).parent.mkdir(parents=True, exist_ok=True)
            (self.guide / rel).write_text(body)
        (self.root / "control-plane").mkdir()
        (self.root / "control-plane/hint.go").write_text('const hint = "see guide/user/08-terminal.md"\n')
        (self.root / "console").mkdir()
        (self.root / "console/menu.ts").write_text(
            'openGuidePage("user/08-terminal");\n'
            'const note = "user/08-terminal-tips";\n'  # a different page that shares the prefix
            'guideLinkProps("user/08-terminal#copy-and-paste");\n'
        )
        self.addCleanup(patch.stopall)
        patch.object(check, "ROOT", str(self.root)).start()
        patch.object(check, "GUIDE", str(self.guide)).start()
        patch.object(check, "DOCS", str(self.root / "docs")).start()
        patch.object(check, "REDIRECTS", str(self.guide / "_redirects.tsv")).start()
        patch.object(check, "REDIRECT_POINTER_ROOTS", (("control-plane", (".go",)), ("console", (".ts",)))).start()

    def errors(self, rows):
        (self.guide / "_redirects.tsv").write_text("# header\n" + rows)
        check._cache.clear()
        findings = check.Findings()
        files = [str(p) for p in self.guide.rglob("*.md")]
        check.check_redirects(files, findings)
        return "\n".join(findings.errors)

    def test_stale_pointers_are_reported_with_the_new_path(self):
        out = self.errors("user/08-terminal.md\tuser/files/terminal.md\n")
        self.assertIn("guide/user/README.md:3: link to 'user/08-terminal.md#copy-and-paste' moved to "
                      "'user/files/terminal.md#copy-and-paste'", out)
        self.assertIn("control-plane/hint.go:1: 'user/08-terminal.md' moved to 'user/files/terminal.md'", out)
        self.assertNotIn("README.ja.md", out)  # it already points at the new page

    def test_page_named_without_extension_in_code(self):
        out = self.errors("user/08-terminal.md\tuser/files/terminal.md\n")
        self.assertIn("console/menu.ts:1: 'user/08-terminal' moved to 'user/files/terminal'", out)
        self.assertNotIn("console/menu.ts:2", out)
        self.assertIn("console/menu.ts:3: 'user/08-terminal' moved to 'user/files/terminal'", out)

    def test_old_page_must_be_gone(self):
        (self.guide / "user/08-terminal.md").write_text("# Terminal\n")
        self.assertIn("still exists", self.errors("user/08-terminal.md\tuser/files/terminal.md\n"))

    def test_new_page_and_anchor_must_exist(self):
        self.assertIn("does not exist", self.errors("user/08-terminal.md\tuser/files/missing.md\n"))
        self.assertIn("no heading with the id 'nope'", self.errors("user/08-terminal.md\tuser/files/terminal.md#nope\n"))

    def test_no_chains_and_no_bad_rows(self):
        self.assertIn("itself redirected", self.errors(
            "user/08-terminal.md\tuser/files/terminal.md\nuser/files/terminal.md\tuser/files/shell.md\n"))
        self.assertIn("two tab-separated columns", self.errors("user/08-terminal.md user/files/terminal.md\n"))
        self.assertIn("English .md page", self.errors("user/08-terminal.ja.md\tuser/files/terminal.ja.md\n"))

    def test_empty_map_is_quiet(self):
        self.assertEqual(self.errors(""), "")


class ConsoleGuideTests(unittest.TestCase):
    """Every guide page id the Console links to exists, with its anchor, in both languages."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        for rel, body in {
            "guide/README.md": "# Guide\n",
            "guide/README.ja.md": "# ガイド\n",
            "guide/user/files/terminal.md": "# Use the terminal\n\n## Copy and paste\n\n## tmux\n",
            "guide/user/files/terminal.ja.md": "# ターミナルを使う\n\n## コピーと貼り付け\n\n## tmux\n",
        }.items():
            (self.root / rel).parent.mkdir(parents=True, exist_ok=True)
            (self.root / rel).write_text(body)
        (self.root / "console/src").mkdir(parents=True)
        self.addCleanup(patch.stopall)
        patch.object(check, "ROOT", str(self.root)).start()
        patch.object(check, "GUIDE", str(self.root / "guide")).start()

    def errors(self, code, name="menu.tsx"):
        (self.root / "console/src" / name).write_text(code)
        check._cache.clear()
        findings = check.Findings()
        check.check_console_guide(findings)
        return "\n".join(findings.errors)

    def test_existing_pages_and_anchors_pass(self):
        self.assertEqual(self.errors(
            'guideLinkProps("README");\n'
            'openGuidePage("user/files/terminal#tmux");\n'
            'guideUrl("user/files/terminal", "tmux");\n'
            'openGuidePage("user/files/terminal", { en: "copy-and-paste", ja: "コピーと貼り付け" });\n'
            'openGuidePage(page);\n'  # not a literal: nothing to check
        ), "")

    def test_missing_page_is_reported(self):
        out = self.errors('\nguideLinkProps("user/files/termnal");\n')
        self.assertIn("console/src/menu.tsx:2: guide page 'user/files/termnal' has no guide/user/files/termnal.md", out)
        self.assertIn("no guide/user/files/termnal.ja.md", out)

    def test_anchor_must_exist_in_each_language(self):
        out = self.errors('openGuidePage("user/files/terminal#copy-and-paste");\n')
        self.assertIn("guide/user/files/terminal.ja.md has no heading with the id 'copy-and-paste'; pass { en, ja }", out)
        self.assertNotIn("terminal.md has no heading", out)
        out = self.errors('openGuidePage("user/files/terminal", { en: "copy", ja: "コピーと貼り付け" });\n')
        self.assertIn("guide/user/files/terminal.md has no heading with the id 'copy'", out)
        self.assertNotIn("ja.md", out)

    def test_anchor_object_in_either_order(self):
        for code in ('openGuidePage("user/files/terminal", { ja: "コピー", en: "copy-and-paste" });\n',
                     "guideLinkProps('user/files/terminal', {\n  'ja':'コピー',\n  \"en\" : `copy-and-paste`,\n});\n"):
            with self.subTest(code=code):
                out = self.errors(code)
                self.assertIn("guide/user/files/terminal.ja.md has no heading with the id 'コピー'", out)
                self.assertNotIn("terminal.md has no heading", out)
        for code in ('openGuidePage("user/files/terminal", { en: "copy-and-paste", ja: "コピー" });\n',
                     'openGuidePage("user/files/terminal", {ja:"コピー と",en:"copy"});\n'):
            with self.subTest(code=code):
                out = self.errors(code)
                self.assertIn("terminal.ja.md has no heading", out)
        self.assertIn("terminal.md has no heading with the id 'copy'",
                      self.errors('openGuidePage("user/files/terminal", {ja:"コピーと貼り付け",en:"copy"});\n'))

    def test_anchor_object_needs_both_languages(self):
        self.assertIn("must give both en and ja", self.errors(
            'openGuidePage("user/files/terminal", { ja: "コピーと貼り付け", en: anchor });\n'))

    def test_guide_file_paths_in_strings_are_reported(self):
        (self.root / "console/src/lib/i18n/locales/en").mkdir(parents=True)
        out = self.errors(
            '"a": "See guide/admin/access/oauth-apps.md.",\n'
            '"b": "(user/files/terminal.ja.md)",\n'
            '"c": "a/b.md becomes a--b, docs/log/28-i18n.md",\n'
            '"d": "トップは guide/README.ja.md です",\n'
            '"e": "参照guide/admin/access/oauth-apps.ja.mdを見る",\n'
            '"f": "（admin/access/oauth-apps.ja.md）",\n',
            name="lib/i18n/locales/en/admin.ts")
        self.assertIn("en/admin.ts:1: 'guide/admin/access/oauth-apps.md' names a guide page", out)
        self.assertIn("en/admin.ts:2: 'user/files/terminal.ja.md' names a guide page", out)
        self.assertNotIn(":3:", out)
        self.assertIn("en/admin.ts:4: 'guide/README.ja.md' names a guide page", out)
        self.assertIn("en/admin.ts:5: 'guide/admin/access/oauth-apps.ja.md' names a guide page", out)
        self.assertIn("en/admin.ts:6: 'admin/access/oauth-apps.ja.md' names a guide page", out)

    def test_test_files_are_skipped(self):
        self.assertEqual(self.errors('guideUrl("user/nope");\n', name="menu.test.ts"), "")


class PoliteTests(unittest.TestCase):
    """The Japanese guide's prose ends in です・ます; the short forms §11 allows pass."""

    def plain(self, body):
        return [s for _, text, item in check.style_blocks(body) for s in check.plain_sentences(text, item)]

    def test_plain_sentences_are_caught(self):
        for body in (
            "見張りはポーリングで読む。\n",
            "管理者が足すと、すぐに伝える。次も読みます。\n",
            "ブラウザ機能は一切無い（ペインも無い）。\n",
            "- 1 つ目です。2 つ目は消す。\n",
            "> 既定のまま使える。\n",
            "数分かかる\nので、応答のあとで終わる。\n",
            "（起動を頼み直す。ECS は同じタスクを返す）。\n",
            "処理は終わった。\n",
            "停止しなかった。\n",
            "結果はよかった。\n",
            "- 処理は終わった。次に進みます\n",
            "- 1 つ目です。停止しなかった。\n",
            "（処理を終了する）。\n",
            "次に進みます。（処理を終了する）。\n",
            "設定は高い。\n",
        ):
            with self.subTest(body=body):
                self.assertNotEqual(self.plain(body), [])

    def test_allowed_short_forms_pass(self):
        for body in (
            "見張りはポーリングで読みます（設定 > 接続）。\n",
            "| 列 | 短い形のまま書く。 |\n",
            "## 見出しは短い形にする。\n",
            "- 箇条書きの断片は短い形のまま\n",
            "- [ ] バックアップを取った。\n",
            "- [手順](x.ja.md)：トークンでつなぐ。\n",
            "- `stop`：コンテナを消す。\n",
            "**秘密は表示しない。** Control Plane が一度だけ返します。\n",
            "「いま rebase した。」と伝えます。\n",
            "`af-watch-hook add` を使ってください。\n",
            "```\n本文ではない。\n```\n",
            "---\naudience: \"全員。\"\n---\n\n本文です。\n",
            "![設定の画面。一覧が並ぶ。](a.png)\n",
            "値は 1 つ、置き場も 1 つ。\n",
            "- 相手にこのセッションを共有していること。\n",
            "**動きかた。** 順に説明します。\n",
            "使いかたは次のとおりです。\n",
            "確認するのは設定の違い。\n",
            "- **VAE がない場合があります**（SDXL 系に多い）。宣言してください\n",
            "既定のまま使います（終了する）。\n",
        ):
            with self.subTest(body=body):
                self.assertEqual(self.plain(body), [])


class JapaneseGuideStyleTests(unittest.TestCase):
    def findings(self, body, rule, name="guide/user/style-example.ja.md"):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / name
            path.parent.mkdir(parents=True)
            path.write_text(body, encoding="utf-8")
            findings = check.Findings()
            with patch.object(check, "ROOT", tmp), patch.object(check, "GUIDE", str(Path(tmp) / "guide")), \
                    patch.object(check, "RELEASE_NOTES", str(Path(tmp) / "notes")):
                rule([str(path)], findings)
            return findings

    def test_periodless_polite_items_are_errors(self):
        for item in (
            "- 設定を保存します",
            "1. アクセスは\n   不要です（設定を確認）",
            "  2) **接続できます**",
            "- [確認します](example.ja.md)",
            "- 前の文です。最後に確認してください",
        ):
            with self.subTest(item=item):
                f = self.findings(f"## 操作\n\n{item}\n", check.check_polite)
                self.assertEqual(len(f.errors), 1, f)
                self.assertIn(":3: polite list item lacks a final 。", f.errors[0])

    def test_periodless_short_forms_pass(self):
        body = (
            "- 設定を保存します。\n"
            "- 必要な設定\n"
            "- [ ] 設定を保存します\n"
            "- [X] 接続できます\n"
            "- [設定](example.ja.md)：変更できます\n"
            "- `save`：設定を保存します\n"
            "- 「設定を保存します」\n"
            "- **設定を保存します。**（保存時の説明）\n"
            "## 設定を保存します\n"
            "~~~markdown\n- 設定を保存します\n~~~\n"
            "> ```markdown\n> - 設定を保存します\n> ```\n"
        )
        self.assertEqual(self.findings(body, check.check_polite).errors, [])

    def test_quote_markers_inside_fences_remain_literal(self):
        body = (
            "```markdown\n> ```\n> 保存する。\n> - 保存します\n"
            "> **保存** を押します。\n> 既定の設定です。\n> ```\n```\n\n"
            "> ~~~markdown\n> > ~~~\n> > - 保存します\n> > ~~~\n> ~~~\n"
        )
        for rule in (check.check_polite, check.check_emphasis, check.check_size,
                     lambda files, f: check.check_vocab(files, f, strict=False)):
            with self.subTest(rule=rule):
                self.assertEqual(self.findings(body, rule), check.Findings())
        f = self.findings(body + "> - 保存します\n", check.check_polite)
        self.assertEqual(len(f.errors), 1, f)
        self.assertIn("polite list item lacks a final 。", f.errors[0])

    def test_inches_do_not_hide_a_plain_sentence(self):
        f = self.findings('サイズは 5" で、次に保存する。続きは "ok です。\n', check.check_polite)
        self.assertEqual(len(f.errors), 1, f)
        self.assertIn("a sentence in the plain style", f.errors[0])

    def test_unnecessary_spaces_after_bold_are_errors(self):
        body = (
            "**保存** を選びます。\n"
            "**取得** します。\n"
            "**PDF** を選びます。\n"
            "| 設定 | **リーダー** に切り替えます。 |\n"
        )
        f = self.findings(body, check.check_emphasis)
        self.assertEqual(len(f.errors), 4, f)
        for number, error in enumerate(f.errors, 1):
            self.assertIn(f":{number}: unnecessary space after bold", error)

    def test_emphasis_spacing_preserves_required_spaces_and_literals(self):
        body = (
            "**保存**を選びます。\n"
            "**保存。** という表示です。\n"
            "**PDF** ファイルを選びます。\n"
            "**注意** もし失敗したら、再試行します。\n"
            "**例** のちほど実行します。\n"
            "**手順** とにかく確認します。\n"
            "「**保存** を選択」と表示します。\n"
            "本文で `**保存** を` と書きます。\n"
            "~~~markdown\n**保存** を選びます。\n~~~\n"
            "<!-- **保存** を選びます。 -->\n"
        )
        self.assertEqual(self.findings(body, check.check_emphasis).errors, [])

    def test_mixed_table_styles_error_at_the_table(self):
        for plain in ("処理は自動である", "設定を保存する", "ログを読む"):
            with self.subTest(plain=plain):
                body = f"## 選択肢\n\n設定 | 動作\n--- | ---\nA | {plain}\nB | ユーザーが選びます。\n"
                f = self.findings(body, check.check_tables)
                self.assertEqual(f.warns, [])
                self.assertEqual(len(f.errors), 1, f)
                self.assertIn(":3: mixed plain and polite table styles", f.errors[0])

    def test_table_styles_are_scoped_to_prose_in_one_table(self):
        body = (
            "| 設定 | 説明 |\n|---|---|\n| A | 設定を保存する |\n\n"
            "| 設定 | 説明 |\n|---|---|\n| B | 設定を保存します。 |\n"
            "| C | 値は二つ |\n| D | 「設定を保存する」 |\n| E | `停止する` |\n\n"
            "~~~\n| 設定 | 説明 |\n|---|---|\n| F | 開始する |\n| G | 開始します。 |\n~~~\n"
        )
        f = self.findings(body, check.check_tables)
        self.assertEqual(f, check.Findings())
        glossary = "| UI | 注記 |\n|---|---|\n| 保存 | 設定を保存する。開きます。 |\n"
        f = self.findings(glossary, check.check_tables, "guide/ref/glossary.ja.md")
        self.assertEqual(f, check.Findings())

    def test_second_wave_wording_errors_in_both_modes(self):
        words = (
            "配備", "既定", "掃除", "畳む", "サインイン方式", "資格情報の扱い", "モデルのルート",
            "要る", "要らない", "要りません", "断る", "断られる", "断ります", "訊く", "たずねる",
            "制約を引き受ける", "持ち物", "持ち主", "命令を取り下げる", "ひとりでに", "面倒を見ます",
            "大もと", "天井", "窓", "代償", "見かた", "分けかた", "付けかた", "しかた",
            "ふだん", "たいてい", "わざと", "いっしょに", "セッションの行", "既に", "無い", "あなた",
        )
        for strict in (False, True):
            for word in words:
                with self.subTest(strict=strict, word=word):
                    f = self.findings(
                        f"\nここに{word}が出ます。\n",
                        lambda files, findings: check.check_vocab(files, findings, strict),
                    )
                    self.assertEqual(f.warns, [])
                    self.assertEqual(len(f.errors), 1, f)
                    self.assertIn(f":2: deprecated wording ({word[:1]}", f.errors[0])

    def test_casual_question_headings_error_in_both_modes(self):
        for strict in (False, True):
            for ending in ("？", "? ##"):
                with self.subTest(strict=strict, ending=ending):
                    f = self.findings(
                        f"## 消した項目は戻せる{ending}\n",
                        lambda files, findings: check.check_vocab(files, findings, strict),
                    )
                    self.assertEqual(f.warns, [])
                    self.assertEqual(len(f.errors), 1, f)
                    self.assertIn(":1: casual question heading", f.errors[0])

    def test_second_wave_wording_ignores_literals_and_glossary_notes(self):
        def vocab(files, findings):
            check.check_vocab(files, findings, strict=False)

        body = (
            "---\naudience: \"あなた\"\n---\n\n"
            "## 「あなたの配備は既定ですか？」という表示\n"
            "「既定」は UI の旧ラベルです。\n"
            "[デフォルト](guide.ja.md#既定)を選びます。\n"
            "コマンドは `配備`、表示は『「あなた」』です。\n"
            "~~~markdown\n## あなたの配備は既定ですか？\n~~~\n"
            "<!-- あなたの配備 -->\n"
            "突然切断された場合は窓口に連絡します。\n"
            "IAM ロールを引き受けるには、認証情報が必要です。\n"
        )
        self.assertEqual(self.findings(body, vocab), check.Findings())
        note = "| 画面 | 備考 |\n|---|---|\n| デフォルト | 旧版は既定と呼びます。 |\n"
        self.assertEqual(self.findings(note, vocab, "guide/ref/glossary.ja.md"), check.Findings())
        f = self.findings("「開始\n\nここは既定です。\n\n終了」\n", vocab)
        self.assertEqual(f.warns, [])
        self.assertEqual(len(f.errors), 1, f)
        self.assertIn(":3: deprecated wording (既定)", f.errors[0])

    def test_monolithic_list_item_errors_across_wrapped_lines(self):
        body = f"- {'あ' * 125}\n  {'い' * 126}\n"
        f = self.findings(body, check.check_size)
        self.assertEqual(f.warns, [])
        self.assertEqual(len(f.errors), 1, f)
        self.assertIn(":1: 251-character list item exceeds the 250-character budget", f.errors[0])

    def test_list_budget_ignores_other_blocks_and_markdown_destinations(self):
        body = (
            f"- {'あ' * 250}\n"
            f"- [短いリンク]({'a' * 260}.ja.md)\n"
            f"- 「{'い' * 260}」\n\n"
            f"段落 {'う' * 260}\n\n"
            f"```md\n- {'え' * 260}\n```\n"
        )
        self.assertEqual(self.findings(body, check.check_size), check.Findings())


class McpCatalogueTests(unittest.TestCase):
    """check_mcp: the generated MCP tool catalogue against the goldens and tools.tsv."""

    WS_AUDIENCES = (
        "assistant-read", "assistant-read-nobrowser", "assistant-session-flags", "assistant-write",
        "assistant-write-nobrowser", "session", "session-all", "session-all-write", "session-chromium",
        "session-chromium-nobrowser", "session-imagegen", "session-memory", "session-peer",
        "session-search", "session-spawn", "session-studio", "session-queue-run", "session-write",
    )

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.addCleanup(patch.stopall)
        patch.object(check, "ROOT", str(self.root)).start()
        self.cat = check._mcp_catalogue()
        # list_alpha: every session and every assistant; list_peer_only: behind one session switch;
        # list_remote: the Control Plane's /mcp only, for members with a read token.
        ws = {a: [] for a in self.WS_AUDIENCES}
        for a in self.WS_AUDIENCES:
            ws[a].append("list_alpha#1")
        for a in ("session-peer", "session-all", "session-all-write"):
            ws[a].append("list_peer_only#1")
        self.ws = {"audiences": ws, "tools": {
            "list_alpha#1": {"name": "list_alpha", "inputSchema": {"required": ["name"]}},
            "list_peer_only#1": {"name": "list_peer_only"},
        }}
        cp = {}
        for ep in ("mcp", "memory"):
            for mem in ("false", "true"):
                for role in ("member", "tenant_admin", "super_admin"):
                    for scope in ("read", "write", "admin:dangerous"):
                        cp[f"{ep} memory={mem} {role} {scope}"] = ["list_remote"] if ep == "mcp" else []
        self.cp = {"audiences": cp, "tools": {"list_remote": {"name": "list_remote"}}}
        self.rows = {
            "list_alpha": "Alpha\tアルファです",
            "list_peer_only": "Peer\tピアです",
            "list_remote": "Remote\tリモートです",
        }
        self.write_inputs()
        self.generate()

    def write_inputs(self):
        for rel, data in ((self.cat.WS_GOLDEN, self.ws), (self.cat.CP_GOLDEN, self.cp)):
            p = self.root / rel
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_text(json.dumps(data))
        tsv = self.root / self.cat.TOOLS_TSV
        tsv.parent.mkdir(parents=True, exist_ok=True)
        tsv.write_text("tool\tgroup\ten\tja\n" + "".join(f"{t}\tg\t{d}\n" for t, d in self.rows.items()))
        (self.root / self.cat.GROUPS_TSV).write_text("group\ten\tja\ng\tGroup\tグループ\n")

    def generate(self):
        for lang, rel in self.cat.PAGES.items():
            p = self.root / rel
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_text(self.cat.render(str(self.root), lang))

    def errors(self):
        findings = check.Findings()
        check.check_mcp(findings)
        return "\n".join(findings.errors)

    def test_generated_pages_pass(self):
        self.assertEqual(self.errors(), "")
        page = (self.root / self.cat.PAGES["en"]).read_text()
        self.assertIn('| `list_alpha` | Alpha | ✓ | ✓ AF read | — | `name` |', page)
        self.assertIn('| `list_peer_only` | Peer | ✓ "Messages between sessions" | — | — | — |', page)
        self.assertIn("| `list_remote` | Remote | — | — | ✓ `read` | — |", page)
        self.assertIn("| `list_peer_only` | ピアです | ✓ 「セッション間メッセージ」 | — | — | — |",
                      (self.root / self.cat.PAGES["ja"]).read_text())

    def test_tool_without_a_row(self):
        del self.rows["list_remote"]
        self.write_inputs()
        self.assertIn("list_remote is advertised by a server but has no description row", self.errors())

    def add_cp_tool(self, name):
        self.cp["tools"][name] = {"name": name}
        for k in self.cp["audiences"]:
            if k.startswith("mcp "):
                self.cp["audiences"][k].append(name)
        self.rows[name] = "New\t新規"
        self.write_inputs()
        self.generate()

    def test_new_tool_names_that_break_the_rule(self):
        # ADR 0135: no af_ prefix, lower-case snake_case, a known verb first.
        for name, why in (
            ("af_foo", "af_ prefix"),
            ("listRepos", "snake_case"),
            ("Get_thing", "snake_case"),
            ("session_list", "known verb"),
            ("delete", "bare verb"),
            ("get", "bare verb"),
        ):
            with self.subTest(name=name):
                self.add_cp_tool(name)
                self.assertIn(f"mcp: {name}: ", self.errors())
                self.assertIn(why, self.errors())
                del self.cp["tools"][name]
                for k in self.cp["audiences"]:
                    if name in self.cp["audiences"][k]:
                        self.cp["audiences"][k].remove(name)
                del self.rows[name]

    def test_a_trailing_newline_is_not_snake_case(self):
        self.assertIn("snake_case", "".join(self.cat.name_problems(["list_foo\n"])))

    def test_grandfathered_and_well_formed_names_pass(self):
        for name in ("af_report", "memory_save", "branch_name", "list_new_thing", "watch"):
            with self.subTest(name=name):
                self.assertEqual(self.cat.name_problems([name]), [])

    def test_row_for_a_tool_no_golden_has(self):
        self.rows["ghost"] = "Ghost\tゴースト"
        self.write_inputs()
        self.assertIn("ghost is in no golden tools/list", self.errors())

    def test_row_without_a_translation(self):
        self.rows["list_alpha"] = "Alpha\t"
        self.write_inputs()
        self.assertIn("list_alpha has no ja description", self.errors())

    def test_page_stale_against_the_golden(self):
        for aud, tools in self.cp["audiences"].items():
            if aud.endswith(" read"):
                tools.clear()  # list_remote now needs a write token
        self.write_inputs()
        self.assertIn(f"{self.cat.PAGES['en']} is stale", self.errors())

    def test_page_stale_against_the_description(self):
        self.rows["list_alpha"] = "Alpha, reworded\tアルファです"
        self.write_inputs()
        err = self.errors()
        self.assertIn(f"{self.cat.PAGES['en']} is stale", err)
        self.assertNotIn(f"{self.cat.PAGES['ja']} is stale", err)

    def test_hand_edited_page(self):
        p = self.root / self.cat.PAGES["ja"]
        p.write_text(p.read_text().replace("アルファです", "アルファ"))
        self.assertIn(f"{self.cat.PAGES['ja']} is stale", self.errors())

    def test_unknown_audience(self):
        self.ws["audiences"]["session-newflag"] = ["list_alpha#1"]
        self.write_inputs()
        self.assertIn("session-newflag are not known", self.errors())

    def test_real_tree_misses_a_row(self):
        """Positive control on the real goldens: dropping one row is caught."""
        patch.stopall()
        real = Path(check.ROOT)
        for rel in (self.cat.WS_GOLDEN, self.cat.CP_GOLDEN, self.cat.GROUPS_TSV):
            (self.root / rel).write_text((real / rel).read_text(encoding="utf-8"), encoding="utf-8")
        lines = (real / self.cat.TOOLS_TSV).read_text(encoding="utf-8").splitlines(keepends=True)
        self.assertTrue(any(line.startswith("create_session\t") for line in lines))
        (self.root / self.cat.TOOLS_TSV).write_text(
            "".join(line for line in lines if not line.startswith("create_session\t")), encoding="utf-8")
        self.assertEqual(self.cat.problems(str(real)), [])
        self.assertEqual(
            self.cat.problems(str(self.root)),
            [f"{self.cat.TOOLS_TSV}: create_session is advertised by a server but has no description row;"
             f" add one, then run {self.cat.GENERATOR}"],
        )

    def test_cp_only_required_parameter_makes_the_page_stale(self):
        self.cp["tools"]["list_remote"]["inputSchema"] = {"required": ["id"]}
        self.write_inputs()
        self.assertIn(f"{self.cat.PAGES['en']} is stale", self.errors())

    def test_required_parameters_shown_per_route_when_they_differ(self):
        for a in ("assistant-read", "assistant-read-nobrowser", "assistant-write", "assistant-write-nobrowser"):
            self.ws["audiences"][a].append("list_remote#1")
        self.ws["tools"]["list_remote#1"] = {"name": "list_remote"}
        self.cp["tools"]["list_remote"]["inputSchema"] = {"required": ["id"]}
        self.write_inputs()
        self.generate()
        self.assertEqual(self.errors(), "")
        self.assertIn("| `list_remote` | Remote | — | ✓ AF read | ✓ `read` | Assistant: —; Outside: `id` |",
                      (self.root / self.cat.PAGES["en"]).read_text())
        self.assertIn("アシスタント: —; 外部: `id` |", (self.root / self.cat.PAGES["ja"]).read_text())

    def test_one_route_with_two_required_lists(self):
        self.ws["tools"]["list_alpha#2"] = {"name": "list_alpha", "inputSchema": {"required": ["other"]}}
        self.ws["audiences"]["session-peer"] = ["list_alpha#2" if k == "list_alpha#1" else k
                                                for k in self.ws["audiences"]["session-peer"]]
        self.write_inputs()
        self.assertIn("list_alpha requires different parameters on audiences of the same route", self.errors())

    def test_tool_in_no_audience(self):
        for keys in self.ws["audiences"].values():
            keys.remove("list_alpha#1")
        self.write_inputs()
        self.assertIn("list_alpha#1 is in 'tools' but in no audience", self.errors())

    def test_cp_tool_in_no_audience(self):
        for keys in self.cp["audiences"].values():
            keys.clear()
        self.write_inputs()
        self.assertIn("list_remote is in 'tools' but in no audience", self.errors())

    def test_tool_in_an_audience_the_rules_cannot_place(self):
        for a in ("session-all", "session-all-write"):
            self.ws["audiences"][a].remove("list_peer_only#1")
        self.write_inputs()
        self.assertIn("list_peer_only is in audience 'session-peer' but", self.errors())
