package selfupdate

import (
	"archive/zip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// testPaths 造一个隔离的升级目录。不能直接用 ResolvePaths()——那会指向测试
// 二进制本身，一跑就把 go test 的可执行文件改名了。
func testPaths(t *testing.T) Paths {
	t.Helper()
	dir := t.TempDir()
	return Paths{
		Dir:          dir,
		Current:      filepath.Join(dir, "artex"),
		New:          filepath.Join(dir, "artex.new"),
		Sum:          filepath.Join(dir, "artex.new.sha256"),
		Old:          filepath.Join(dir, "artex.old"),
		Marker:       filepath.Join(dir, "artex.upgrade.json"),
		Notice:       filepath.Join(dir, "artex.upgrade.notice.json"),
		SkillsNew:    filepath.Join(dir, "artex.skills.new"),
		SkillsSum:    filepath.Join(dir, "artex.skills.new.sha256"),
		SkillsOld:    filepath.Join(dir, "artex.skills.old"),
		SkillsFailed: filepath.Join(dir, "artex.skills.failed"),
		SkillsSwap:   filepath.Join(dir, "artex.skills.swap"),
	}
}

// fakeBin 写一个可执行的壳脚本冒充 artex。smokeTest 只是用 -h 拉起它看退出码，
// 脚本完全够用，而且比编译一个真二进制快得多。
func fakeBin(t *testing.T, path, marker string, exitCode int) {
	t.Helper()
	script := "#!/bin/sh\necho " + marker + "\nexit " + itoa(exitCode) + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("写入假二进制 %s: %v", path, err)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	return string(rune('0' + n))
}

// stage 把 bin 布置成"已暂存待换装"的样子：写好 artex.new 和它的校验和。
func stage(t *testing.T, p Paths, marker string, exitCode int) {
	t.Helper()
	fakeBin(t, p.New, marker, exitCode)
	sum, err := fileSHA256(p.New)
	if err != nil {
		t.Fatalf("计算校验和: %v", err)
	}
	if err := os.WriteFile(p.Sum, []byte(sum), 0o644); err != nil {
		t.Fatalf("写入校验和: %v", err)
	}
}

func readAll(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 %s: %v", path, err)
	}
	return string(b)
}

func requireUnix(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("假二进制用的是 sh 脚本，Windows 上跑不了")
	}
}

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b       string
		want       int
		comparable bool
	}{
		{"0.3.7", "0.3.8", -1, true},
		{"0.3.8", "0.3.7", 1, true},
		{"0.3.7", "0.3.7", 0, true},
		{"v0.3.7", "0.3.8", -1, true}, // build.sh 去掉 v，tag 带 v，两边都要认
		{"0.3.7", "v0.3.7", 0, true},
		{"0.9.0", "0.10.0", -1, true}, // 按数字比而不是字典序
		{"1.0.0", "0.99.99", 1, true},
		// 开发构建必须判为不可比较，否则会被正式版覆盖掉未提交的改动。
		{"dev", "0.3.8", 0, false},
		{"0.3.7-2-gabc1234", "0.3.8", 0, false},
		{"0.3.7-dirty", "0.3.8", 0, false},
		{"0.3", "0.3.8", 0, false},
		{"", "0.3.8", 0, false},
	}
	for _, c := range cases {
		got, ok := CompareVersions(c.a, c.b)
		if ok != c.comparable {
			t.Errorf("CompareVersions(%q,%q) comparable=%v, 期望 %v", c.a, c.b, ok, c.comparable)
			continue
		}
		if ok && got != c.want {
			t.Errorf("CompareVersions(%q,%q)=%d, 期望 %d", c.a, c.b, got, c.want)
		}
	}
}

func TestResolvePathsNaming(t *testing.T) {
	p, err := ResolvePaths()
	if err != nil {
		t.Fatalf("ResolvePaths: %v", err)
	}
	// 关键不变量：所有升级文件都和可执行文件同目录。落到 CWD 会让服务化运行
	// （工作目录可能是 /）时的换装彻底失效。
	for name, path := range map[string]string{
		"New": p.New, "Sum": p.Sum, "Old": p.Old, "Marker": p.Marker, "Notice": p.Notice,
		"SkillsNew": p.SkillsNew, "SkillsSum": p.SkillsSum, "SkillsOld": p.SkillsOld,
	} {
		if filepath.Dir(path) != p.Dir {
			t.Errorf("%s 不在可执行文件目录下: %s (期望 %s)", name, path, p.Dir)
		}
	}
	// Windows 上 .new/.old 必须保留 .exe，否则冒烟测试和换装后的执行都会失败。
	if runtime.GOOS == "windows" {
		if !strings.HasSuffix(p.New, ".exe") || !strings.HasSuffix(p.Old, ".exe") {
			t.Errorf("Windows 上 .new/.old 必须以 .exe 结尾: new=%s old=%s", p.New, p.Old)
		}
	}
}

func TestVerifyStagedRejectsTamperedBinary(t *testing.T) {
	requireUnix(t)
	p := testPaths(t)
	stage(t, p, "new", 0)

	// 校验和写好之后再改动文件，模拟下载损坏 / 被掉包。
	fakeBin(t, p.New, "tampered", 0)
	if err := verifyStaged(p); err == nil {
		t.Fatal("期望 SHA256 不匹配被拒绝，却通过了")
	}
}

func TestVerifyStagedRejectsUnrunnableBinary(t *testing.T) {
	requireUnix(t)
	p := testPaths(t)
	stage(t, p, "broken", 1) // 能执行但退出码非 0

	if err := verifyStaged(p); err == nil {
		t.Fatal("期望冒烟测试失败被拒绝，却通过了")
	}
}

func TestApplyStagedHappyPath(t *testing.T) {
	requireUnix(t)
	p := testPaths(t)
	fakeBin(t, p.Current, "old", 0)
	stage(t, p, "new", 0)
	if err := writeMarker(p.Marker, marker{From: "0.3.7", To: "0.3.8"}); err != nil {
		t.Fatalf("写标记: %v", err)
	}

	action, st := applyStaged(p, "")
	if action != Restart {
		t.Fatalf("期望 Restart，得到 %v", action)
	}
	if !st.Pending {
		t.Error("换装后状态应为 Pending")
	}
	if !strings.Contains(readAll(t, p.Current), "new") {
		t.Error("artex 应已被替换为新版本")
	}
	if !strings.Contains(readAll(t, p.Old), "old") {
		t.Error("旧版本应备份到 artex.old")
	}
	if _, err := os.Stat(p.New); !os.IsNotExist(err) {
		t.Error("换装后 artex.new 应已消失")
	}
	if _, err := os.Stat(p.Sum); !os.IsNotExist(err) {
		t.Error("换装后校验和文件应已清理")
	}
	// 标记必须留着，下一次启动（跑的是新版）靠它计数、必要时回滚。
	if _, ok := readMarker(p.Marker); !ok {
		t.Error("换装后升级标记应保留")
	}
}

func TestApplyStagedKeepsCurrentWhenVerifyFails(t *testing.T) {
	requireUnix(t)
	p := testPaths(t)
	fakeBin(t, p.Current, "old", 0)
	stage(t, p, "new", 0)
	fakeBin(t, p.New, "tampered", 0) // 破坏校验和

	action, st := applyStaged(p, "")
	if action != Continue {
		t.Fatalf("校验失败时期望 Continue，得到 %v", action)
	}
	if !st.FailedStage {
		t.Error("状态应标记为 FailedStage")
	}
	if !strings.Contains(readAll(t, p.Current), "old") {
		t.Fatal("校验失败时绝不能动当前版本")
	}
	if _, err := os.Stat(p.New); !os.IsNotExist(err) {
		t.Error("校验失败的暂存件应被清理，否则下次启动会再试一遍")
	}
}

func TestSwapOverwritesPreviousBackup(t *testing.T) {
	requireUnix(t)
	p := testPaths(t)
	fakeBin(t, p.Current, "v2", 0)
	fakeBin(t, p.Old, "v1", 0) // 上一轮升级留下的备份
	stage(t, p, "v3", 0)

	if err := swap(p); err != nil {
		t.Fatalf("swap: %v", err)
	}
	if !strings.Contains(readAll(t, p.Current), "v3") {
		t.Error("应换装到 v3")
	}
	if !strings.Contains(readAll(t, p.Old), "v2") {
		t.Error("备份应更新为刚被换下的 v2")
	}
}

func TestConfirmCountsAttemptsThenRollsBack(t *testing.T) {
	requireUnix(t)
	p := testPaths(t)
	fakeBin(t, p.Current, "broken-new", 0)
	fakeBin(t, p.Old, "good-old", 0)
	m := marker{From: "0.3.7", To: "0.3.8"}

	// 前 maxAttempts 次启动只累计计数，让新版有机会自己站稳。
	for i := 1; i <= maxAttempts; i++ {
		action, st := confirmOrRollback(p, m, "")
		if action != Continue {
			t.Fatalf("第 %d 次尝试期望 Continue，得到 %v", i, action)
		}
		if !st.Pending {
			t.Errorf("第 %d 次尝试状态应为 Pending", i)
		}
		got, ok := readMarker(p.Marker)
		if !ok || got.Attempts != i {
			t.Fatalf("第 %d 次尝试后 attempts=%d（ok=%v），期望 %d", i, got.Attempts, ok, i)
		}
		m = got
	}

	// 再崩一次就超限，自动把旧版换回来并持久化一次性跨重启通知。
	action, st := confirmOrRollback(p, m, "")
	if action != Restart {
		t.Fatalf("超过尝试上限时期望 Restart，得到 %v", action)
	}
	if !st.RolledBack {
		t.Error("状态应标记为 RolledBack")
	}
	if !strings.Contains(readAll(t, p.Current), "good-old") {
		t.Fatal("应已回滚到旧版本")
	}
	if _, err := os.Stat(p.Marker); !os.IsNotExist(err) {
		t.Error("回滚后标记应清除，否则会无限回滚")
	}
	// 起不来的那个版本留作排查，不直接删。
	if _, err := os.Stat(p.Current + ".failed"); err != nil {
		t.Error("失败的版本应保留为 .failed 供排查")
	}

	// 下一轮重启（跑回旧版）：bootstrap 必须把持久化的回滚提示交给前端，并消费掉通知文件。
	nextAction, nextState := bootstrap(p, "")
	if nextAction != Continue {
		t.Fatalf("回滚后旧版启动期望 Continue，得到 %v", nextAction)
	}
	if !nextState.RolledBack || !strings.Contains(nextState.Detail, "0.3.7") || !strings.Contains(nextState.Detail, "0.3.8") {
		t.Fatalf("回滚后旧版未拿到预期通知: %+v", nextState)
	}
	if _, err := os.Stat(p.Notice); !os.IsNotExist(err) {
		t.Error("跨重启通知消费后应已删除，避免后续正常重启反复提醒")
	}

	// 再下一次正常启动：通知已消费，状态应恢复干净。
	cleanAction, cleanState := bootstrap(p, "")
	if cleanAction != Continue || cleanState.RolledBack || cleanState.Detail != "" {
		t.Fatalf("通知消费后再次启动应干净，得到 action=%v state=%+v", cleanAction, cleanState)
	}
}

func TestManualRollbackIsReversible(t *testing.T) {
	requireUnix(t)
	p := testPaths(t)
	fakeBin(t, p.Current, "v2", 0)
	fakeBin(t, p.Old, "v1", 0)

	// Rollback() 走 ResolvePaths()，这里直接测底层的交换语义。
	tmp := p.Current + ".swap"
	if err := os.Rename(p.Current, tmp); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(p.Old, p.Current); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, p.Old); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readAll(t, p.Current), "v1") {
		t.Error("回滚后当前版本应是 v1")
	}
	if !strings.Contains(readAll(t, p.Old), "v2") {
		t.Error("回滚后备份应变成 v2，这样还能再滚回去")
	}
}

func TestParseSums(t *testing.T) {
	const (
		linuxSum = "1111111111111111111111111111111111111111111111111111111111111111"
		winSum   = "ABCDEF0000000000000000000000000000000000000000000000000000000000"
	)
	// sha256sum 输出是双空格分隔；shasum -a 256 在二进制模式下会给文件名加 *。
	raw := linuxSum + "  artex-0.3.8-linux-amd64.zip\n" +
		winSum + " *artex-0.3.8-windows-amd64.zip\n" +
		"\n" +
		"garbage line\n" + // 恰好两个字段，但第一个不是摘要
		"deadbeef  artex-0.3.8-darwin-arm64.zip\n" // 摘要长度不对

	out := parseSums(raw)
	if out["artex-0.3.8-linux-amd64.zip"] != linuxSum {
		t.Errorf("linux 条目解析错误: %v", out)
	}
	// 摘要统一小写，比对时才不会因大小写误判为不匹配。
	if got := out["artex-0.3.8-windows-amd64.zip"]; got != strings.ToLower(winSum) {
		t.Errorf("windows 条目错误（* 前缀应剥离、摘要应转小写）: %q", got)
	}
	if len(out) != 2 {
		t.Errorf("应忽略空行、非摘要行和长度不对的行，得到 %v", out)
	}
}

func TestExtractBinaryFindsNestedEntry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("包内基名在 Windows 上是 artex.exe，此用例按 Unix 命名构造")
	}
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "release.zip")

	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	// 真实发布包的结构：artex-<版本>-<os>-<arch>/artex，外加若干干扰文件。
	for name, body := range map[string]string{
		"artex-0.3.8-linux-amd64/README.md":           "readme",
		"artex-0.3.8-linux-amd64/skills/a.md":         "skill",
		"artex-0.3.8-linux-amd64/artex":               "#!/bin/sh\nexit 0\n",
		"artex-0.3.8-linux-amd64/config.example.json": "{}",
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()

	dst := filepath.Join(dir, "out")
	if err := extractBinary(zipPath, dst); err != nil {
		t.Fatalf("extractBinary: %v", err)
	}
	if got := readAll(t, dst); !strings.Contains(got, "exit 0") {
		t.Errorf("解压出来的不是 artex 可执行文件: %q", got)
	}
	info, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Error("解压出的二进制必须带执行位")
	}
}

func TestExtractBinaryMissingEntry(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "release.zip")
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, _ := zw.Create("artex-0.3.8-linux-amd64/README.md")
	_, _ = w.Write([]byte("readme"))
	_ = zw.Close()
	f.Close()

	if err := extractBinary(zipPath, filepath.Join(dir, "out")); err == nil {
		t.Fatal("包内没有可执行文件时应报错")
	}
}

func TestCheckURLRejectsNonGitHub(t *testing.T) {
	bad := []string{
		"http://github.com/x",           // 非 HTTPS
		"https://evil.com/artex.zip",    // 域名不在白名单
		"https://github.com.evil.com/x", // 后缀伪装
		"https://raw.githubusercontent.com.evil.com/x",
	}
	for _, raw := range bad {
		u := mustParse(t, raw)
		if err := checkURL(u); err == nil {
			t.Errorf("checkURL(%q) 应当拒绝", raw)
		}
	}
	good := []string{
		"https://api.github.com/repos/x/releases/latest",
		"https://objects.githubusercontent.com/blah",
		"https://GitHub.com/x", // 域名大小写不敏感
	}
	for _, raw := range good {
		u := mustParse(t, raw)
		if err := checkURL(u); err != nil {
			t.Errorf("checkURL(%q) 应当放行，却报错: %v", raw, err)
		}
	}
}

func TestAssetNameMatchesBuildScript(t *testing.T) {
	// build.sh 的 package_binary 用的是 artex-<版本>-<os>-<arch>.zip，且版本号
	// 去掉了 v 前缀。这里对错一个字符，所有平台的一键更新都会找不到资产。
	if got := AssetName("v0.3.8", "linux", "amd64"); got != "artex-0.3.8-linux-amd64.zip" {
		t.Errorf("AssetName = %q", got)
	}
	if got := AssetName("0.3.8", "windows", "amd64"); got != "artex-0.3.8-windows-amd64.zip" {
		t.Errorf("AssetName = %q", got)
	}
}

func mustParse(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("解析 %q: %v", raw, err)
	}
	return u
}

func TestSettleClearsMarkerAndStopsRollback(t *testing.T) {
	requireUnix(t)
	p := testPaths(t)
	fakeBin(t, p.Current, "new", 0)
	fakeBin(t, p.Old, "old", 0)
	if err := writeMarker(p.Marker, marker{From: "0.3.7", To: "0.3.8", Attempts: 2}); err != nil {
		t.Fatal(err)
	}

	settle(p)

	if _, err := os.Stat(p.Marker); !os.IsNotExist(err) {
		t.Fatal("确认稳定后升级标记必须清除")
	}
	// 标记没了，后续正常重启就不会再累计次数、也不会误触发回滚。
	if _, ok := readMarker(p.Marker); ok {
		t.Error("标记读取应失败")
	}
	// 备份要留着，用户还能手动回滚。
	if _, err := os.Stat(p.Old); err != nil {
		t.Error("确认稳定后仍应保留上一版本备份")
	}
}

func TestSettleIsNoopWithoutMarker(t *testing.T) {
	requireUnix(t)
	p := testPaths(t)
	fakeBin(t, p.Current, "cur", 0)
	settle(p) // 普通启动路径，不该 panic 也不该动任何文件
	if _, err := os.Stat(p.Current); err != nil {
		t.Error("无标记时 settle 不应影响任何文件")
	}
}

func TestRepoPointsToCustomUpstream(t *testing.T) {
	if Repo != "a19353433291/ARTEX-Go" {
		t.Fatalf("Repo = %q, want a19353433291/ARTEX-Go", Repo)
	}
	if !strings.Contains(latestURL, Repo) {
		t.Fatalf("latestURL = %q should reference %q", latestURL, Repo)
	}
}

func writeFileTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func stageSkills(t *testing.T, p Paths, files map[string]string) {
	t.Helper()
	writeFileTree(t, p.SkillsNew, files)
	sum, err := dirSHA256(p.SkillsNew)
	if err != nil {
		t.Fatalf("dirSHA256: %v", err)
	}
	if err := os.WriteFile(p.SkillsSum, []byte(sum), 0o644); err != nil {
		t.Fatalf("write SkillsSum: %v", err)
	}
}

func TestExtractSkillsSafetyAndFiltering(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "release.zip")
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, body := range map[string]string{
		"artex-0.3.16-linux-amd64/artex":                                      "bin",
		"artex-0.3.16-linux-amd64/skills/ck-router/SKILL.md":                  "router v2",
		"artex-0.3.16-linux-amd64/skills/ck-router/rules/00-priority.md":      "rules v2",
		"artex-0.3.16-linux-amd64/skills/api-recon/scripts/node_modules/x.js": "skip me",
		"artex-0.3.16-linux-amd64/skills/web-recon/SKILL.md.bak.old":          "skip bak",
		"artex-0.3.16-linux-amd64/skills/../escape.txt":                       "should ignore",
		"artex-0.3.16-linux-amd64/skills/bad/../../escape2.txt":               "should ignore",
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()

	dst := filepath.Join(dir, "out-skills")
	n, err := extractSkills(zipPath, dst)
	if err != nil {
		t.Fatalf("extractSkills: %v", err)
	}
	if n != 1 {
		t.Fatalf("提取 skill 数量 = %d, 期望 1", n)
	}
	if got := readAll(t, filepath.Join(dst, "ck-router", "SKILL.md")); got != "router v2" {
		t.Errorf("ck-router/SKILL.md = %q", got)
	}
	if got := readAll(t, filepath.Join(dst, "ck-router", "rules", "00-priority.md")); got != "rules v2" {
		t.Errorf("rules = %q", got)
	}
	if _, err := os.Stat(filepath.Join(dst, "api-recon", "scripts", "node_modules")); !os.IsNotExist(err) {
		t.Error("node_modules 不应被解压")
	}
	if _, err := os.Stat(filepath.Join(dst, "web-recon", "SKILL.md.bak.old")); !os.IsNotExist(err) {
		t.Error(".bak. 文件不应被解压")
	}
	if _, err := os.Stat(filepath.Join(dir, "escape.txt")); !os.IsNotExist(err) {
		t.Error("zip-slip 路径不应写出")
	}
}

func TestSkillsSyncAndAutoRollbackPreservesUserSkills(t *testing.T) {
	requireUnix(t)
	p := testPaths(t)
	skillDir := filepath.Join(t.TempDir(), "skills")

	// 旧环境：1 个内置 skill（含本地 node_modules）+ 1 个用户自建 skill
	fakeBin(t, p.Current, "old-bin", 0)
	writeFileTree(t, skillDir, map[string]string{
		"api-recon/SKILL.md":                      "api-recon v1",
		"api-recon/scripts/package-lock.json":     `{"lock":1}`,
		"api-recon/scripts/node_modules/pkg/a.js": "installed-dep",
		"my-custom-skill/SKILL.md":                "user private skill",
	})

	// 暂存新版：更新 api-recon（lockfile 未变，不含 node_modules）+ 新增 new-builtin
	stage(t, p, "new-bin", 0)
	stageSkills(t, p, map[string]string{
		"api-recon/SKILL.md":                  "api-recon v2",
		"api-recon/scripts/package-lock.json": `{"lock":1}`,
		"new-builtin/SKILL.md":                "brand new skill",
	})
	if err := writeMarker(p.Marker, marker{From: "0.3.15", To: "0.3.16"}); err != nil {
		t.Fatal(err)
	}

	// ① 换装：二进制与 skills 一起升级，用户自建 skill 与 node_modules 均保留
	action, st := bootstrap(p, skillDir)
	if action != Restart || !st.Pending {
		t.Fatalf("换装期望 Restart+Pending，得到 action=%v st=%+v", action, st)
	}
	if got := readAll(t, filepath.Join(skillDir, "api-recon", "SKILL.md")); got != "api-recon v2" {
		t.Fatalf("api-recon 未更新: %q", got)
	}
	if got := readAll(t, filepath.Join(skillDir, "api-recon", "scripts", "node_modules", "pkg", "a.js")); got != "installed-dep" {
		t.Fatalf("lockfile 未变时 node_modules 应保留: %q", got)
	}
	if got := readAll(t, filepath.Join(skillDir, "new-builtin", "SKILL.md")); got != "brand new skill" {
		t.Fatalf("新增 skill 未落盘: %q", got)
	}
	if got := readAll(t, filepath.Join(skillDir, "my-custom-skill", "SKILL.md")); got != "user private skill" {
		t.Fatalf("用户自建 skill 不应被改动: %q", got)
	}

	// ② 新版连续崩溃触发自动回滚
	for range maxAttempts {
		a, _ := bootstrap(p, skillDir)
		if a != Continue {
			t.Fatalf("前 %d 次尝试应为 Continue，得到 %v", maxAttempts, a)
		}
	}
	rbAction, rbState := bootstrap(p, skillDir)
	if rbAction != Restart || !rbState.RolledBack {
		t.Fatalf("超限期望 Restart+RolledBack，得到 %v %+v", rbAction, rbState)
	}
	// 还原旧版 api-recon（含 node_modules）、移除新增的 new-builtin、不动用户自建 skill
	if got := readAll(t, filepath.Join(skillDir, "api-recon", "SKILL.md")); got != "api-recon v1" {
		t.Fatalf("回滚后 api-recon 应恢复 v1: %q", got)
	}
	if got := readAll(t, filepath.Join(skillDir, "api-recon", "scripts", "node_modules", "pkg", "a.js")); got != "installed-dep" {
		t.Fatalf("回滚后 node_modules 应保留: %q", got)
	}
	if _, err := os.Stat(filepath.Join(skillDir, "new-builtin")); !os.IsNotExist(err) {
		t.Error("回滚后本次新增的 new-builtin 应被移除")
	}
	if got := readAll(t, filepath.Join(skillDir, "my-custom-skill", "SKILL.md")); got != "user private skill" {
		t.Fatalf("回滚后用户自建 skill 仍应完好: %q", got)
	}

	// ③ 旧版重启拿到回滚通知
	postAction, postState := bootstrap(p, skillDir)
	if postAction != Continue || !postState.RolledBack || postState.Detail == "" {
		t.Fatalf("回滚重启后应收到通知，得到 %v %+v", postAction, postState)
	}
}

func TestManualRollbackReversibleWithSkills(t *testing.T) {
	requireUnix(t)
	p := testPaths(t)
	skillDir := filepath.Join(t.TempDir(), "skills")

	fakeBin(t, p.Current, "v1-bin", 0)
	writeFileTree(t, skillDir, map[string]string{
		"ck-router/SKILL.md": "router v1",
		"user-own/SKILL.md":  "keep me",
	})
	stage(t, p, "v2-bin", 0)
	stageSkills(t, p, map[string]string{
		"ck-router/SKILL.md": "router v2",
		"added-v2/SKILL.md":  "only in v2",
	})
	if err := writeMarker(p.Marker, marker{From: "0.3.15", To: "0.3.16"}); err != nil {
		t.Fatal(err)
	}

	if action, _ := bootstrap(p, skillDir); action != Restart {
		t.Fatalf("换装期望 Restart，得到 %v", action)
	}
	settle(p)

	// 第一次手动回滚：v2 → v1
	if err := manualRollback(p, skillDir); err != nil {
		t.Fatalf("第一次 manualRollback: %v", err)
	}
	if !strings.Contains(readAll(t, p.Current), "v1-bin") {
		t.Error("回滚后二进制应为 v1")
	}
	if got := readAll(t, filepath.Join(skillDir, "ck-router", "SKILL.md")); got != "router v1" {
		t.Errorf("回滚后 ck-router 应为 v1，得到 %q", got)
	}
	if _, err := os.Stat(filepath.Join(skillDir, "added-v2")); !os.IsNotExist(err) {
		t.Error("回滚到 v1 后 added-v2 应暂时移出")
	}
	if got := readAll(t, filepath.Join(skillDir, "user-own", "SKILL.md")); got != "keep me" {
		t.Error("用户自建 skill 不应受影响")
	}

	// 第二次手动回滚：v1 → v2（可逆切回）
	if err := manualRollback(p, skillDir); err != nil {
		t.Fatalf("第二次 manualRollback: %v", err)
	}
	if !strings.Contains(readAll(t, p.Current), "v2-bin") {
		t.Error("再次回滚后二进制应切回 v2")
	}
	if got := readAll(t, filepath.Join(skillDir, "ck-router", "SKILL.md")); got != "router v2" {
		t.Errorf("再次回滚后 ck-router 应切回 v2，得到 %q", got)
	}
	if got := readAll(t, filepath.Join(skillDir, "added-v2", "SKILL.md")); got != "only in v2" {
		t.Errorf("再次回滚后 added-v2 应恢复，得到 %q", got)
	}
}

func TestApplyStagedRejectsTamperedSkillsWithoutTouchingCurrent(t *testing.T) {
	requireUnix(t)
	p := testPaths(t)
	skillDir := filepath.Join(t.TempDir(), "skills")

	fakeBin(t, p.Current, "old-bin", 0)
	writeFileTree(t, skillDir, map[string]string{"ck-router/SKILL.md": "router v1"})
	stage(t, p, "new-bin", 0)
	stageSkills(t, p, map[string]string{"ck-router/SKILL.md": "router v2"})

	// 篡改暂存的 skill 文件
	writeFileTree(t, p.SkillsNew, map[string]string{"ck-router/SKILL.md": "TAMPERED"})

	action, st := bootstrap(p, skillDir)
	if action != Continue || !st.FailedStage {
		t.Fatalf("篡改 skills 应被拒绝并 Continue+FailedStage，得到 %v %+v", action, st)
	}
	if !strings.Contains(readAll(t, p.Current), "old-bin") {
		t.Error("skills 校验失败时不应替换二进制")
	}
	if got := readAll(t, filepath.Join(skillDir, "ck-router", "SKILL.md")); got != "router v1" {
		t.Error("skills 校验失败时不应改动现有 skills")
	}
	if _, err := os.Stat(p.SkillsNew); !os.IsNotExist(err) {
		t.Error("校验失败的 artex.skills.new 应被清理")
	}
}
