package selfupdate

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

const (
	// maxSkillsSize 限制发布包内 skills/ 解压总大小，防止 zip bomb 写满磁盘。
	maxSkillsSize = 512 << 20 // 512 MiB
	// maxSkillsFiles 限制发布包内 skills/ 文件总数。
	maxSkillsFiles = 20_000
	// skillsManifestName 记录换装前备份了哪些 skill、新增了哪些 skill，供自动与手动回滚使用。
	skillsManifestName = ".artex-skills-manifest.json"
)

type skillsManifest struct {
	Replaced []string `json:"replaced,omitempty"` // 升级前已存在、被新版替换的 skill（备份在 p.SkillsOld/<name>）
	Added    []string `json:"added,omitempty"`    // 本次升级新引入的 skill（升级前 skillDir 中不存在）
	Removed  []string `json:"removed,omitempty"`  // 手动回滚时暂时移出 skillDir 的 skill（存于 p.SkillsOld/<name>，可再次滚回）
}

func readSkillsManifest(dir string) (skillsManifest, bool) {
	b, err := os.ReadFile(filepath.Join(dir, skillsManifestName))
	if err != nil {
		return skillsManifest{}, false
	}
	var m skillsManifest
	if json.Unmarshal(b, &m) != nil {
		return skillsManifest{}, false
	}
	return m, true
}

func writeSkillsManifest(dir string, m skillsManifest) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, skillsManifestName), b, 0o644)
}

// extractSkills 从发布包 zip 中安全提取 skills/<skillName>/... 到 dstDir。
// 返回提取出的顶层 skill 目录数量；如果发布包不含 skills/（兼容旧包），返回 0, nil。
func extractSkills(zipPath, dstDir string) (int, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return 0, fmt.Errorf("打开发布包: %w", err)
	}
	defer zr.Close()

	skillDirs := map[string]bool{}
	var totalBytes int64
	fileCount := 0

	for _, entry := range zr.File {
		skillName, relPath, ok := parseZipSkillPath(entry.Name)
		if !ok {
			continue
		}
		if shouldSkipSkillRel(relPath) {
			continue
		}
		// 拒绝符号链接，防止通过软链跳出目标目录。
		if entry.Mode()&os.ModeSymlink != 0 {
			return 0, fmt.Errorf("发布包 skills/%s 包含符号链接 %q，拒绝解压", skillName, relPath)
		}
		if entry.FileInfo().IsDir() || relPath == "" {
			continue
		}
		fileCount++
		if fileCount > maxSkillsFiles {
			return 0, fmt.Errorf("发布包内 skills 文件数超过上限 (%d)", maxSkillsFiles)
		}

		target := filepath.Join(dstDir, skillName, filepath.FromSlash(relPath))
		if !isSubPath(dstDir, target) {
			return 0, fmt.Errorf("发布包 skills 路径越界: %s", entry.Name)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return 0, fmt.Errorf("创建父目录 %s: %w", relPath, err)
		}
		skillDirs[skillName] = true

		rc, err := entry.Open()
		if err != nil {
			return 0, fmt.Errorf("读取 %s: %w", entry.Name, err)
		}
		perm := entry.Mode().Perm()
		if perm == 0 {
			perm = 0o644
		}
		f, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
		if err != nil {
			_ = rc.Close()
			return 0, fmt.Errorf("写出 %s: %w", relPath, err)
		}
		remain := maxSkillsSize - totalBytes
		n, copyErr := io.Copy(f, io.LimitReader(rc, remain+1))
		closeErr := f.Close()
		_ = rc.Close()
		if copyErr != nil {
			return 0, fmt.Errorf("解压 %s: %w", entry.Name, copyErr)
		}
		if closeErr != nil {
			return 0, fmt.Errorf("关闭 %s: %w", relPath, closeErr)
		}
		totalBytes += n
		if totalBytes > maxSkillsSize {
			return 0, fmt.Errorf("发布包内 skills 解压总大小超过 %s，拒绝解压", humanSize(maxSkillsSize))
		}
	}

	return len(skillDirs), nil
}

// parseZipSkillPath 解析形如 "artex-0.3.16-linux-amd64/skills/<name>/<rel>" 或
// "skills/<name>/<rel>" 的 zip 条目路径，返回 (skillName, relPath, ok)。
func parseZipSkillPath(entryName string) (string, string, bool) {
	cleaned := strings.ReplaceAll(entryName, "\\", "/")
	cleaned = strings.TrimPrefix(cleaned, "./")
	parts := strings.Split(cleaned, "/")

	idx := -1
	for i, seg := range parts {
		if seg == "skills" {
			idx = i
			break
		}
	}
	if idx < 0 || idx+1 >= len(parts) {
		return "", "", false
	}
	skillName := parts[idx+1]
	if !isSafeSkillDirName(skillName) {
		return "", "", false
	}
	rest := parts[idx+2:]
	// 过滤末尾空段（目录条目以 "/" 结尾）
	for len(rest) > 0 && rest[len(rest)-1] == "" {
		rest = rest[:len(rest)-1]
	}
	for _, seg := range rest {
		if seg == "" || seg == "." || seg == ".." {
			return "", "", false
		}
	}
	rel := path.Join(rest...)
	if rel == "." {
		rel = ""
	}
	return skillName, rel, true
}

func isSafeSkillDirName(name string) bool {
	if name == "" || name == "." || name == ".." || strings.HasPrefix(name, ".") {
		return false
	}
	if strings.ContainsAny(name, `/\:`) {
		return false
	}
	return true
}

func shouldSkipSkillRel(rel string) bool {
	if rel == "" {
		return false
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "node_modules" || seg == "__pycache__" || seg == ".git" || strings.Contains(seg, ".bak.") {
			return true
		}
	}
	return false
}

func isSubPath(root, target string) bool {
	absRoot, err1 := filepath.Abs(root)
	absTarget, err2 := filepath.Abs(target)
	if err1 != nil || err2 != nil {
		return false
	}
	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// dirSHA256 对整个目录树计算确定性 SHA256（按排序后的相对路径 + 文件内容），
// 用于在换装前二次校验暂存的 artex.skills.new 未被篡改或损坏。
func dirSHA256(root string) (string, error) {
	var files []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("暂存目录包含非法符号链接: %s", p)
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(files)

	h := sha256.New()
	for _, rel := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		fSum, err := fileSHA256(full)
		if err != nil {
			return "", fmt.Errorf("计算 %s 校验和: %w", rel, err)
		}
		_, _ = fmt.Fprintf(h, "%s\x00%s\n", rel, fSum)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// verifyStagedSkills 校验暂存的 skills 目录（如果存在）。不存在则视为无需同步。
func verifyStagedSkills(p Paths) error {
	if _, err := os.Stat(p.SkillsNew); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("检查暂存 skills 目录: %w", err)
	}
	want, err := os.ReadFile(p.SkillsSum)
	if err != nil {
		return fmt.Errorf("读取 skills 校验和: %w", err)
	}
	got, err := dirSHA256(p.SkillsNew)
	if err != nil {
		return fmt.Errorf("计算 skills 校验和: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(string(want)), got) {
		return errors.New("skills 校验和不匹配（暂存文件损坏或被篡改）")
	}
	return nil
}

// swapSkills 按 skill 目录粒度把 p.SkillsNew 同步进 skillDir：
//   - 已存在的同名内置 skill 备份到 p.SkillsOld/<name>，再换入新版；
//   - 新增的内置 skill 直接移入 skillDir/<name> 并在 manifest 中登记为 Added；
//   - 用户自建的 skill 不在 p.SkillsNew 中，原封不动保留；
//   - 中途任一步失败自动撤销已做的移动，保证 skillDir 不处于半更新状态。
func swapSkills(p Paths, skillDir string) error {
	if strings.TrimSpace(skillDir) == "" {
		return nil
	}
	if _, err := os.Stat(p.SkillsNew); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("检查暂存 skills: %w", err)
	}
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		return fmt.Errorf("创建 skill 目录 %s: %w", skillDir, err)
	}

	entries, err := os.ReadDir(p.SkillsNew)
	if err != nil {
		return fmt.Errorf("读取暂存 skills: %w", err)
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() && isSafeSkillDirName(e.Name()) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		_ = os.RemoveAll(p.SkillsNew)
		_ = os.Remove(p.SkillsSum)
		return nil
	}

	// 清空上一轮的备份目录并重建
	if err := os.RemoveAll(p.SkillsOld); err != nil {
		return fmt.Errorf("清理旧 skills 备份: %w", err)
	}
	if err := os.MkdirAll(p.SkillsOld, 0o755); err != nil {
		return fmt.Errorf("创建 skills 备份目录: %w", err)
	}

	var replaced, added []string
	revert := func() {
		for _, name := range added {
			_ = moveDir(filepath.Join(skillDir, name), filepath.Join(p.SkillsNew, name))
		}
		for _, name := range replaced {
			live := filepath.Join(skillDir, name)
			old := filepath.Join(p.SkillsOld, name)
			preserveNodeModulesIfUnchanged(live, old)
			_ = moveDir(live, filepath.Join(p.SkillsNew, name))
			_ = moveDir(old, live)
		}
		_ = os.RemoveAll(p.SkillsOld)
	}

	for _, name := range names {
		src := filepath.Join(p.SkillsNew, name)
		dst := filepath.Join(skillDir, name)
		bak := filepath.Join(p.SkillsOld, name)

		existed := false
		if _, err := os.Stat(dst); err == nil {
			existed = true
			if err := moveDir(dst, bak); err != nil {
				revert()
				return fmt.Errorf("备份 skill %s: %w", name, err)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			revert()
			return fmt.Errorf("检查 skill %s: %w", name, err)
		}

		if err := moveDir(src, dst); err != nil {
			if existed {
				_ = moveDir(bak, dst)
			}
			revert()
			return fmt.Errorf("装入 skill %s: %w", name, err)
		}
		if existed {
			// 如果旧版里装了本地依赖（如 api-recon/scripts/node_modules）且 package-lock.json 未变，
			// 无缝迁移到新版，避免升级后运行时依赖丢失。
			preserveNodeModulesIfUnchanged(bak, dst)
			replaced = append(replaced, name)
		} else {
			added = append(added, name)
		}
	}

	if err := writeSkillsManifest(p.SkillsOld, skillsManifest{
		Replaced: replaced,
		Added:    added,
	}); err != nil {
		log.Printf("[update] 写 skills 备份清单失败（不影响运行，但回滚不会还原 skills）：%v", err)
	}
	_ = os.RemoveAll(p.SkillsNew)
	_ = os.Remove(p.SkillsSum)
	log.Printf("[update] 已同步内置 skills：更新 %d 个，新增 %d 个", len(replaced), len(added))
	return nil
}

// rollbackSkillsAuto 在新版本连续崩溃触发自动回滚时，还原上一版本备份的 skills，
// 并把本次升级新增或失败替换的 skill 移到 p.SkillsFailed 留作排查。
func rollbackSkillsAuto(p Paths, skillDir string) error {
	if strings.TrimSpace(skillDir) == "" {
		return nil
	}
	m, ok := readSkillsManifest(p.SkillsOld)
	if !ok {
		return nil
	}
	_ = os.RemoveAll(p.SkillsFailed)
	_ = os.MkdirAll(p.SkillsFailed, 0o755)

	var firstErr error
	recordErr := func(err error) {
		if firstErr == nil {
			firstErr = err
		}
	}

	for _, name := range m.Replaced {
		if !isSafeSkillDirName(name) {
			continue
		}
		live := filepath.Join(skillDir, name)
		old := filepath.Join(p.SkillsOld, name)
		failed := filepath.Join(p.SkillsFailed, name)

		if _, err := os.Stat(old); err != nil {
			continue
		}
		if _, err := os.Stat(live); err == nil {
			preserveNodeModulesIfUnchanged(live, old)
			if err := moveDir(live, failed); err != nil {
				recordErr(fmt.Errorf("移走失败 skill %s: %w", name, err))
				continue
			}
		}
		if err := moveDir(old, live); err != nil {
			recordErr(fmt.Errorf("恢复 skill %s: %w", name, err))
		}
	}

	for _, name := range m.Added {
		if !isSafeSkillDirName(name) {
			continue
		}
		live := filepath.Join(skillDir, name)
		failed := filepath.Join(p.SkillsFailed, name)
		if _, err := os.Stat(live); err == nil {
			if err := moveDir(live, failed); err != nil {
				recordErr(fmt.Errorf("移除新增 skill %s: %w", name, err))
			}
		}
	}

	if firstErr == nil {
		_ = os.RemoveAll(p.SkillsOld)
		log.Printf("[update] 已回滚内置 skills（恢复 %d 个，移除新增 %d 个）", len(m.Replaced), len(m.Added))
	}
	return firstErr
}

// rollbackSkillsManual 在用户主动点"回滚到上一版本"时可逆地交换 skills：
//   - Replaced 里的 skill 在 skillDir 与 p.SkillsOld 之间互换；
//   - Added（本次升级新增的）移入 p.SkillsOld 并记为 Removed；
//   - Removed（上一轮手动回滚移出的）从 p.SkillsOld 移回 skillDir 并记为 Added；
// 这样和二进制回滚一样，支持反复来回切换。
func rollbackSkillsManual(p Paths, skillDir string) error {
	if strings.TrimSpace(skillDir) == "" {
		return nil
	}
	m, ok := readSkillsManifest(p.SkillsOld)
	if !ok {
		return nil
	}
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		return fmt.Errorf("创建 skill 目录 %s: %w", skillDir, err)
	}
	_ = os.RemoveAll(p.SkillsSwap)
	if err := os.MkdirAll(p.SkillsSwap, 0o755); err != nil {
		return fmt.Errorf("创建 skills 交换目录: %w", err)
	}
	defer os.RemoveAll(p.SkillsSwap)

	var nextReplaced, nextAdded, nextRemoved []string

	for _, name := range m.Replaced {
		if !isSafeSkillDirName(name) {
			continue
		}
		live := filepath.Join(skillDir, name)
		old := filepath.Join(p.SkillsOld, name)
		tmp := filepath.Join(p.SkillsSwap, name)
		if _, err := os.Stat(old); err != nil {
			continue
		}
		hadLive := false
		if _, err := os.Stat(live); err == nil {
			hadLive = true
			preserveNodeModulesIfUnchanged(live, old)
			if err := moveDir(live, tmp); err != nil {
				return fmt.Errorf("暂存当前 skill %s: %w", name, err)
			}
		}
		if err := moveDir(old, live); err != nil {
			if hadLive {
				_ = moveDir(tmp, live)
			}
			return fmt.Errorf("恢复上一版 skill %s: %w", name, err)
		}
		if hadLive {
			if err := moveDir(tmp, old); err != nil {
				log.Printf("[update] 回滚后归档 skill %s 失败（不影响运行）：%v", name, err)
			}
		}
		nextReplaced = append(nextReplaced, name)
	}

	for _, name := range m.Added {
		if !isSafeSkillDirName(name) {
			continue
		}
		live := filepath.Join(skillDir, name)
		old := filepath.Join(p.SkillsOld, name)
		if _, err := os.Stat(live); err == nil {
			_ = os.RemoveAll(old)
			if err := moveDir(live, old); err != nil {
				return fmt.Errorf("移出新增 skill %s: %w", name, err)
			}
			nextRemoved = append(nextRemoved, name)
		}
	}

	for _, name := range m.Removed {
		if !isSafeSkillDirName(name) {
			continue
		}
		live := filepath.Join(skillDir, name)
		old := filepath.Join(p.SkillsOld, name)
		if _, err := os.Stat(old); err == nil {
			_ = os.RemoveAll(live)
			if err := moveDir(old, live); err != nil {
				return fmt.Errorf("恢复 skill %s: %w", name, err)
			}
			nextAdded = append(nextAdded, name)
		}
	}

	if err := writeSkillsManifest(p.SkillsOld, skillsManifest{
		Replaced: nextReplaced,
		Added:    nextAdded,
		Removed:  nextRemoved,
	}); err != nil {
		log.Printf("[update] 更新 skills 回滚清单失败：%v", err)
	}
	log.Printf("[update] 已手动切换内置 skills（互换 %d，移出 %d，恢复 %d）",
		len(nextReplaced), len(nextRemoved), len(nextAdded))
	return nil
}

// preserveNodeModulesIfUnchanged 在替换某 skill 目录时，若旧目录里存在
// scripts/node_modules、新目录不含它，且两边 scripts/package-lock.json 摘要一致，
// 就把 node_modules 直接挪过来，避免 api-recon 等带本地依赖的 skill 升级后失效。
func preserveNodeModulesIfUnchanged(fromSkillDir, toSkillDir string) {
	oldNM := filepath.Join(fromSkillDir, "scripts", "node_modules")
	newNM := filepath.Join(toSkillDir, "scripts", "node_modules")
	if info, err := os.Stat(oldNM); err != nil || !info.IsDir() {
		return
	}
	if _, err := os.Stat(newNM); err == nil {
		return
	}
	oldLock, err1 := fileSHA256(filepath.Join(fromSkillDir, "scripts", "package-lock.json"))
	newLock, err2 := fileSHA256(filepath.Join(toSkillDir, "scripts", "package-lock.json"))
	if err1 != nil || err2 != nil || oldLock != newLock {
		return
	}
	if err := moveDir(oldNM, newNM); err != nil {
		log.Printf("[update] 迁移 %s 失败（可后续在目录内重新 npm ci）：%v", oldNM, err)
	}
}

// moveDir 移动目录：同文件系统走原子 os.Rename，跨挂载点（EXDEV）自动降级为递归复制+删除。
func moveDir(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	} else if !isCrossDeviceErr(err) {
		return err
	}
	if err := copyDir(src, dst); err != nil {
		_ = os.RemoveAll(dst)
		return err
	}
	return os.RemoveAll(src)
}

func isCrossDeviceErr(err error) bool {
	var linkErr *os.LinkError
	if errors.As(err, &linkErr) {
		if errors.Is(linkErr.Err, syscall.EXDEV) {
			return true
		}
	}
	return errors.Is(err, syscall.EXDEV)
}

func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if d.Type()&os.ModeSymlink != 0 {
			linkTarget, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(linkTarget, target)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return copyFile(p, target, info.Mode().Perm())
	})
}

func copyFile(src, dst string, perm fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if perm == 0 {
		perm = 0o644
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
