# Tests for daybook-flags (fixtures only: readings are injected into the pure functions, nothing is run).
import importlib.machinery, importlib.util, os, tempfile, unittest

HERE = os.path.dirname(os.path.abspath(__file__))


def load():
    path = os.path.join(HERE, "daybook-flags")
    spec = importlib.util.spec_from_loader("daybook_flags", importlib.machinery.SourceFileLoader("daybook_flags", path))
    m = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(m)
    return m


hf = load()
GIB = 1 << 30
NOW = 1_800_000_000


def conf(**kw):
    c = hf.parse_conf("")
    c.update(MOUNT_PATH="/mnt/a", SPACE_FILE="/tmp/b.json", **kw)
    return c


def readings(**kw):
    r = {"collector": {"active": True, "health_t": NOW - 5}}
    r.update(kw)
    return r


def mount(pct):
    return {"avail": int(pct * GIB), "size": 100 * GIB}


def space(pct, age=60):
    return {"at": NOW - age, "free": int(pct * GIB), "total": 100 * GIB}


def run(r, st=None, c=None):
    return hf.evaluate(r, c or conf(), st or {}, NOW, "myserver")


class Flags(unittest.TestCase):
    def test_space_thresholds(self):
        for pct, level in [(50, None), (10.01, None), (10, "warn"), (9.5, "warn"), (5.01, "warn"), (5, "crit"), (4.9, "crit")]:
            al, _ = run(readings(mount=mount(pct), space=space(50)))
            self.assertEqual([a.level for a in al], [level] if level else [], pct)
        al, _ = run(readings(mount=mount(50), space=space(4)))
        self.assertEqual([(a.key, a.level) for a in al], [("space.space", "crit")])
        self.assertIn("10 %", run(readings(mount=mount(9)))[0][0].detail)  # names the threshold
        self.assertIn("5 %", run(readings(mount=mount(3)))[0][0].detail)

    def test_space_file_stale(self):
        al, _ = run(readings(space=space(50, age=3 * 3600)))
        self.assertEqual([(a.key, a.level) for a in al], [("space.stale", "warn")])
        al, _ = run(readings(space=None))  # file missing or unreadable
        self.assertEqual([(a.key, a.level) for a in al], [("space.stale", "warn")])
        al, _ = run(readings(space=space(50, age=3599)))
        self.assertEqual(al, [])

    def test_mount_timeout(self):
        al, st = run(readings(mount=None))
        self.assertEqual([(a.key, a.level) for a in al], [("mount.answer", "warn")])
        self.assertIn("not answering", al[0].title)
        al2, _ = run(readings(mount=None), st)  # still silent: edge-triggered
        self.assertEqual(al2, [])

    def test_collector_down_and_stale_health(self):
        al, _ = run(readings(collector={"active": False, "health_t": NOW - 5}))
        self.assertEqual([(a.key, a.level) for a in al], [("collector.down", "crit")])
        al, _ = run(readings(collector={"active": True, "health_t": NOW - 500}))
        self.assertEqual([(a.key, a.level) for a in al], [("collector.stale", "warn")])
        al, _ = run(readings(collector={"active": True, "health_t": None}))
        self.assertEqual([a.key for a in al], ["collector.stale"])
        # down: the stale check is skipped (health is old because it is down)
        al, _ = run(readings(collector={"active": False, "health_t": NOW - 500}))
        self.assertEqual([a.key for a in al], ["collector.down"])

    def test_collector_memory_anon(self):
        mx = 200 << 20
        al, _ = run(readings(mem={"anon": int(mx * 0.95), "max": mx}))
        self.assertEqual([(a.key, a.level) for a in al], [("daybook.mem", "warn")])
        self.assertIn("anon", al[0].detail)
        self.assertEqual(run(readings(mem={"anon": int(mx * 0.5), "max": mx}))[0], [])
        self.assertEqual(run(readings(mem={"anon": 10, "max": None}))[0], [])  # MemoryMax=infinity: skipped
        self.assertEqual(run(readings(mem={"anon": None, "max": mx}))[0], [])  # memory.stat unreadable: skipped
        # a latched memory warning clears once anon is low
        al, st = run(readings(mem={"anon": 45 << 20, "max": mx}), st={"daybook.mem": "warn"})
        self.assertEqual([(a.key, a.level) for a in al], [("daybook.mem", "info")])
        self.assertNotIn("daybook.mem", st)

    def test_collector_restarts(self):
        al, st = run(readings(mem={"restarts": 2}))
        self.assertEqual([(a.key, a.level) for a in al], [("collector.restarts", "warn")])
        self.assertIn("2 time(s)", al[0].detail)
        self.assertEqual(run(readings(mem={"restarts": 2}), st=st)[0], [])  # no repeat
        al, _ = run(readings(mem={"restarts": 0}), st=st)
        self.assertEqual([(a.key, a.level) for a in al], [("collector.restarts", "info")])
        self.assertEqual(run(readings(mem={"restarts": None}))[0], [])

    def test_edge_and_clear(self):
        al, st = run(readings(mount=mount(9)))
        self.assertEqual([a.level for a in al], ["warn"])
        self.assertEqual(run(readings(mount=mount(8)), st)[0], [])  # same level: silent
        al, st = run(readings(mount=mount(4)), st)  # worse: one crit
        self.assertEqual([a.level for a in al], ["crit"])
        # hysteresis: 5.5 % is above crit (5) but under crit+1, so crit stays
        al, st = run(readings(mount=mount(5.5)), st)
        self.assertEqual(al, [])
        al, st = run(readings(mount=mount(7)), st)  # crit clears into warn
        self.assertEqual([a.level for a in al], ["warn"])
        al, st = run(readings(mount=mount(10.5)), st)  # warn holds until 11
        self.assertEqual(al, [])
        al, st = run(readings(mount=mount(12)), st)
        self.assertEqual([a.level for a in al], ["info"])
        self.assertTrue(al[0].detail.rstrip().endswith("No action needed."))
        self.assertEqual(st, {})
        self.assertEqual(run(readings(mount=mount(12)), st)[0], [])

    def test_conf_bad_values_fall_back(self):
        c = hf.parse_conf("MOUNT_WARN_PCT=abc\nMOUNT_CRIT_PCT=-3\nSPACE_WARN_PCT=4\nSPACE_CRIT_PCT=8\nHEALTH_STALE_SEC=0\n"
                          "DAYBOOK_MEM_WARN_PCT=250\nMOUNT_TIMEOUT_SEC=x\n# comment\nGARBAGE\nUNKNOWN=1\n")
        d = hf.parse_conf("")
        for k in ("MOUNT_WARN_PCT", "MOUNT_CRIT_PCT", "SPACE_WARN_PCT", "SPACE_CRIT_PCT", "HEALTH_STALE_SEC",
                  "DAYBOOK_MEM_WARN_PCT", "MOUNT_TIMEOUT_SEC"):
            self.assertEqual(c[k], d[k], k)
        self.assertEqual((d["MOUNT_WARN_PCT"], d["MOUNT_CRIT_PCT"], d["HEALTH_STALE_SEC"], d["DAYBOOK_MEM_WARN_PCT"]), (10, 5, 120, 90))
        c = hf.parse_conf('MOUNT_WARN_PCT = 20\nMOUNT_CRIT_PCT=3\nMOUNT_PATH="/data"\n')
        self.assertEqual((c["MOUNT_WARN_PCT"], c["MOUNT_CRIT_PCT"], c["MOUNT_PATH"]), (20, 3, "/data"))

    def test_title_prefix_and_length(self):
        al, _ = run(readings(mount=mount(3), space=space(3, age=9999), mem={"anon": 99, "max": 100, "restarts": 1},
                             collector={"active": False, "health_t": 0}))
        self.assertGreaterEqual(len(al), 4)
        for a in al:
            self.assertTrue(a.title.startswith("myserver monitoring: "), a.title)
            self.assertLessEqual(len(a.title), 80)
        self.assertEqual(len(hf.title("myserver", "x" * 200)), 80)

    def test_look_command_and_prefix(self):
        al, _ = run(readings(mount=mount(3)))
        self.assertTrue(al[0].detail.endswith("\n\ndf -h /mnt/a"), al[0].detail)
        c = conf(LOOK_PREFIX="ssh me@host")
        al, _ = run(readings(mount=mount(3)), c=c)
        self.assertTrue(al[0].detail.endswith("\n\nssh me@host df -h /mnt/a"), al[0].detail)

    def test_generic_conf_no_storage_no_sender(self):
        with open(os.path.join(HERE, "daybook-flags.conf")) as f:
            c = hf.parse_conf(f.read())
        self.assertEqual((c["MOUNT_PATH"], c["SPACE_FILE"], c["ALERT_CMD"], c["ALERT_NAME"], c["LOOK_PREFIX"]), ("", "", "", "", ""))
        self.assertEqual(hf.wanted(c), [])  # no storage readings are taken
        out = []
        al, _ = run(readings(collector={"active": False, "health_t": None}), c=c)
        rc, fl, fails = hf.deliver(al, c, {}, 0, lambda *a: None, send=lambda argv: self.fail("no sender"), out=out.append)
        self.assertEqual((rc, fl, fails), (0, {"collector.down": "crit"}, 0))  # printed counts as delivered
        self.assertEqual(len(out), 1)
        self.assertIn("myserver monitoring: ", out[0])

    def test_space_file(self):
        with tempfile.TemporaryDirectory() as d:
            p = os.path.join(d, "space.json")
            with open(p, "w") as f:
                f.write('{"at": 5, "space": {"total": 4, "used": 3, "free": 1}}')  # what daybook-space writes
            self.assertEqual(hf.read_space({"SPACE_FILE": p}), {"at": 5, "free": 1, "total": 4})
            self.assertIsNone(hf.read_space({"SPACE_FILE": p + ".none"}))

    def test_alert_cmd_argv(self):
        c = conf(ALERT_CMD="/opt/send alert")
        al, _ = run(readings(mount=mount(3)), c=c)
        argv = hf.alert_argv(c, al[0])
        self.assertEqual(argv[0], "/opt/send alert")  # one argv item, never split or put through a shell
        self.assertEqual(len(argv), 5)  # command + exactly four arguments
        self.assertEqual(argv[1], "crit")
        self.assertRegex(argv[2], r"^[A-Za-z0-9._-]+$")
        self.assertEqual(argv[3], al[0].title)
        self.assertEqual(argv[4], al[0].detail)
        got = []
        rc, fl, _ = hf.deliver(al, c, {}, 0, lambda *a: None, send=lambda a: got.append(a) or 0, out=lambda s: self.fail(s))
        self.assertEqual((rc, got, fl), (0, [argv], {"mount.space": "crit"}))

    def three(self):  # three alerts at once: the mount crit, the space file stale, collector down
        c = conf(ALERT_CMD="/x")
        r = readings(mount=mount(3), space=None, collector={"active": False, "health_t": None})
        al, _ = run(r, c=c)
        self.assertEqual([a.key for a in al], ["mount.space", "space.stale", "collector.down"])
        return c, r, al

    def test_partial_failure_resends_only_the_failed(self):
        c, r, al = self.three()
        saves, sent = [], []
        def send(argv):
            sent.append(argv[3])
            return 1 if len(sent) == 3 else 0
        rc, fl, fails = hf.deliver(al, c, {}, 0, lambda f, n: saves.append((dict(f), n)), send=send)
        self.assertEqual((rc, fails, len(sent)), (1, 1, 3))
        self.assertEqual(saves[0][0], {"mount.space": "crit"})  # saved after each successful send
        self.assertEqual(saves[1][0], {"mount.space": "crit", "space.stale": "warn"})
        self.assertEqual(fl, saves[-1][0])
        self.assertNotIn("collector.down", fl)
        again, _ = run(r, fl, c)  # next run: only the third
        self.assertEqual([a.key for a in again], ["collector.down"])
        rc, fl2, fails2 = hf.deliver(again, c, fl, fails, lambda *a: None, send=lambda a: 0)
        self.assertEqual((rc, fails2, "collector.down" in fl2), (0, 0, True))  # success resets the streak

    def test_deadline_stops_sending(self):
        c, r, al = self.three()
        now = [0.0]
        sent = []
        def send(argv):
            sent.append(argv[3])
            now[0] += 40
            return 0
        rc, fl, fails = hf.deliver(al, c, {}, 0, lambda *a: None, send=send, clock=lambda: now[0], start=0.0)
        self.assertEqual(len(sent), 2)  # 0 s and 40 s go; at 80 s the budget is spent
        self.assertEqual((rc, sorted(fl)), (0, ["mount.space", "space.stale"]))
        again, _ = run(r, fl, c)
        self.assertEqual([a.key for a in again], ["collector.down"])  # the rest goes next run

    def test_sender_failure_streak_exits_once(self):
        c, r, al = self.three()
        out, fl, fails, codes = [], {}, 0, []
        for _ in range(3):
            todo, _ = run(r, fl, c)
            rc, fl, fails = hf.deliver(todo, c, fl, fails, lambda *a: None, send=lambda a: 1, out=out.append)
            codes.append(rc)
        self.assertEqual((codes, fails), ([1, 0, 0], 3))
        self.assertEqual([o for o in out if "still failing" in o], ["daybook-flags: sender still failing, 2 runs", "daybook-flags: sender still failing, 3 runs"])
        todo, _ = run(r, fl, c)
        rc, fl, fails = hf.deliver(todo, c, fl, fails, lambda *a: None, send=lambda a: 0, out=out.append)
        self.assertEqual((rc, fails), (0, 0))
        todo, _ = run(r, fl, c)
        self.assertEqual(todo, [])

    def test_state_file_roundtrip_with_streak(self):
        import tempfile
        d = tempfile.mkdtemp()
        p = os.path.join(d, "s", "state.json")
        hf.save_state(p, {"mount.space": "crit"}, 2)
        self.assertEqual(hf.load_state(p), ({"mount.space": "crit"}, 2))
        self.assertEqual(hf.load_state(os.path.join(d, "none")), ({}, 0))

    def test_df_target_must_be_the_mount(self):
        ok = "Mounted on Avail 1B-blocks\n/srv/media 5000 10000\n"
        self.assertEqual(hf.parse_df(ok, "/srv/media"), {"avail": 5000, "size": 10000})
        self.assertEqual(hf.parse_df(ok, "/srv/media/"), {"avail": 5000, "size": 10000})
        root = "Mounted on Avail 1B-blocks\n/ 5000 10000\n"  # the share dropped: df answers for the root filesystem
        self.assertIsNone(hf.parse_df(root, "/srv/media"))
        self.assertIsNone(hf.parse_df("garbage", "/srv/media"))
        al, _ = run(readings(mount=hf.parse_df(root, "/srv/media")))
        self.assertIn("not answering", al[0].title)

    def test_systemctl_timeout_is_not_down(self):
        al, _ = run(readings(collector={"active": None, "health_t": NOW - 5000}))
        self.assertEqual(al, [])
        al, st = run(readings(collector={"active": False, "health_t": None}))
        al, _ = run(readings(collector={"active": None, "health_t": None}), st)  # no recovery either
        self.assertEqual(al, [])

    def test_is_active_text(self):
        # only inactive or failed is down; a state in between (a restart under way) or no answer skips the check
        for out, want in [("active\n", True), ("inactive\n", False), ("failed\n", False), ("activating\n", None),
                          ("deactivating\n", None), ("reloading\n", None), ("", None), ("unknown\n", None), ("maintenance\n", None)]:
            self.assertIs(hf.collector_active(out), want, out)
        old_sh, old_health = hf.sh, hf.HEALTH
        try:
            hf.HEALTH = os.path.join(HERE, "no-such-health.json")
            for rc, out, want in [(3, "activating\n", None), (3, "inactive\n", False), (0, "active\n", True)]:
                hf.sh = lambda argv, timeout, rc=rc, out=out: (rc, out)
                self.assertIs(hf.read_collector()["active"], want, out)
        finally:
            hf.sh, hf.HEALTH = old_sh, old_health

    def test_quiet_run_ends_streak(self):
        c = conf(ALERT_CMD="/x")
        saves = []
        rc, fl, fails = hf.deliver([], c, {"mount.space": "crit"}, 2, lambda f, n: saves.append((dict(f), n)), send=lambda a: 1)
        self.assertEqual((rc, fl, fails, saves), (0, {"mount.space": "crit"}, 0, [({"mount.space": "crit"}, 0)]))
        saves.clear()
        self.assertEqual(hf.deliver([], c, {}, 0, lambda f, n: saves.append(n), send=lambda a: 1), (0, {}, 0))
        self.assertEqual(saves, [])  # nothing to send and no streak: nothing written


if __name__ == "__main__":
    unittest.main()
