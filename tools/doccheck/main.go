// Command doccheck 是文档质量门禁，由 `make check-docs`（scripts/check.sh 第 6 步）调用。
//
// 检查三件事（AGENTS.md「文档同步」与 T0.4 验收）：
//  1. 所有 Markdown 文件内的相对链接与锚点都能解析——锚点按 GitHub 的
//     slug 规则计算（小写、去掉标点、空格变连字符、重复标题加 -1 后缀），
//     中文标题同样适用；
//  2. docs/adr/README.md 索引与目录下的 ADR 文件互相一致；
//  3. docs/contract-coverage.md 里的 TestContract_* 测试名与源码双向一致，
//     没有测试的契约行必须显式标注「待实现」。
//
// 它是开发工具，不进入发行二进制。
package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

var (
	mdLink     = regexp.MustCompile(`\[([^\]]*)\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)
	headingRe  = regexp.MustCompile(`^(#{1,6})\s+(.*?)\s*$`)
	contractRe = regexp.MustCompile(`TestContract_[A-Za-z0-9_]+`)
	adrRefRe   = regexp.MustCompile(`\d{4}-[a-z0-9-]+\.md`)
	contractID = regexp.MustCompile(`^C\d+$`)
)

type problem struct {
	file string
	line string
	msg  string
}

type stats struct {
	mdFiles, links, adrs int
}

func main() {
	probs, st, err := run(".")
	if err != nil {
		fmt.Fprintln(os.Stderr, "doccheck:", err)
		os.Exit(2)
	}
	for _, p := range probs {
		fmt.Printf("%s:%s: %s\n", p.file, p.line, p.msg)
	}
	fmt.Printf("doccheck: md=%d links=%d adrs=%d problems=%d\n", st.mdFiles, st.links, st.adrs, len(probs))
	if len(probs) > 0 {
		os.Exit(1)
	}
}

func run(root string) ([]problem, stats, error) {
	var (
		mdFiles  []string
		allFiles = map[string]bool{}
	)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "bin", "dist", "node_modules":
				return fs.SkipDir
			}
			return nil
		}
		clean := filepath.Clean(p)
		allFiles[clean] = true
		if strings.HasSuffix(clean, ".md") {
			mdFiles = append(mdFiles, clean)
		}
		return nil
	})
	if err != nil {
		return nil, stats{}, err
	}

	// 第一遍：收集每个 md 文件的标题锚点集合。
	slugs := map[string]map[string]int{}
	for _, f := range mdFiles {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, stats{}, err
		}
		slugs[f] = headingSlugs(data)
	}

	// 第二遍：逐文件检查链接。
	var probs []problem
	st := stats{mdFiles: len(mdFiles)}
	for _, f := range mdFiles {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, stats{}, err
		}
		st.links += checkLinks(f, data, slugs, allFiles, &probs)
	}

	checkADRIndex(&probs, &st, allFiles)
	checkContractCoverage(&probs)
	return probs, st, nil
}

// headingSlugs 解析 ATX 标题并按 github-slugger 规则生成锚点集合，
// 重复标题按 GitHub 惯例追加 -1、-2……
func headingSlugs(data []byte) map[string]int {
	seen := map[string]int{}
	out := map[string]int{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		m := headingRe.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		base := githubSlug(stripInline(m[2]))
		if base == "" {
			continue
		}
		seen[base]++
		key := base
		if seen[base] > 1 {
			key = fmt.Sprintf("%s-%d", base, seen[base]-1)
		}
		out[key] = 1
	}
	return out
}

// githubSlug 复刻 github-slugger：小写；删除字母/数字/组合标记/下划线/
// 连字符/空格以外的字符；每个空格替换为连字符。
func githubSlug(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == ' ':
			b.WriteRune('-')
		case r == '-' || r == '_' ||
			unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r):
			b.WriteRune(r)
		}
	}
	return b.String()
}

// stripInline 去掉标题里的行内标记（代码点、链接），只留下参与 slug 的文本。
func stripInline(s string) string {
	s = strings.ReplaceAll(s, "`", "")
	s = mdLink.ReplaceAllString(s, "$1")
	return s
}

// checkLinks 检查一个 md 文件里的所有相对链接与锚点，返回链接总数。
func checkLinks(path string, data []byte, slugs map[string]map[string]int, allFiles map[string]bool, probs *[]problem) int {
	base := filepath.Dir(path)
	n := 0
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := sc.Text()
		for _, m := range mdLink.FindAllStringSubmatch(line, -1) {
			n++
			target := strings.Trim(m[2], "<>")
			filePart, frag := target, ""
			if k := strings.Index(target, "#"); k >= 0 {
				filePart, frag = target[:k], target[k+1:]
			}
			if strings.Contains(filePart, "://") || strings.HasPrefix(filePart, "mailto:") {
				continue // 外部链接不做网络检查
			}
			at := func(msg string) {
				*probs = append(*probs, problem{file: path, line: fmt.Sprint(lineNo), msg: msg})
			}
			if filePart == "" { // [text](#anchor)：本文件锚点
				if frag != "" && slugs[path][frag] == 0 {
					at("本文件锚点 #" + frag + " 不存在")
				}
				continue
			}
			resolved := filepath.Clean(filepath.Join(base, filePart))
			if !allFiles[resolved] {
				if allFiles[resolved+".md"] {
					resolved += ".md"
				} else {
					at("链接目标 " + filePart + " 不存在")
					continue
				}
			}
			if frag != "" && slugs[resolved][frag] == 0 {
				at("锚点 #" + frag + " 在 " + filePart + " 中不存在")
			}
		}
	}
	return n
}

// checkADRIndex 校验 docs/adr/README.md 与目录内 ADR 文件互相一致。
func checkADRIndex(probs *[]problem, st *stats, allFiles map[string]bool) {
	const dir = "docs" + string(filepath.Separator) + "adr"
	index := filepath.Join(dir, "README.md")
	data, err := os.ReadFile(index)
	if err != nil {
		*probs = append(*probs, problem{file: index, line: "-", msg: "ADR 索引缺失：" + err.Error()})
		return
	}
	text := string(data)
	entries, err := os.ReadDir(dir)
	if err != nil {
		*probs = append(*probs, problem{file: dir, line: "-", msg: "无法读取 ADR 目录：" + err.Error()})
		return
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || name == "README.md" || !strings.HasSuffix(name, ".md") {
			continue
		}
		st.adrs++
		if !strings.Contains(text, name) {
			*probs = append(*probs, problem{file: index, line: "-", msg: "ADR 文件未列入索引：" + name})
		}
	}
	for _, ref := range adrRefRe.FindAllString(text, -1) {
		if !allFiles[filepath.Clean(filepath.Join(dir, ref))] {
			*probs = append(*probs, problem{file: index, line: "-", msg: "索引引用的 ADR 不存在：" + ref})
		}
	}
}

// checkContractCoverage 校验契约覆盖表：表里的测试名必须存在于源码；
// 源码里的 TestContract_* 必须出现在表中；两者皆无的契约行必须标注「待实现」。
func checkContractCoverage(probs *[]problem) {
	const covPath = "docs" + string(filepath.Separator) + "contract-coverage.md"
	data, err := os.ReadFile(covPath)
	if err != nil {
		*probs = append(*probs, problem{file: covPath, line: "-", msg: "契约覆盖表缺失：" + err.Error()})
		return
	}

	tableTests := map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := sc.Text()
		for _, name := range contractRe.FindAllString(line, -1) {
			tableTests[name] = true
		}
		if !strings.HasPrefix(strings.TrimSpace(line), "|") {
			continue
		}
		// 只对「契约行」（首格为 C 编号）强制要求测试名或「待实现」，
		// 表头与分隔行（| - | - |）不参与。
		cells := strings.Split(line, "|")
		if len(cells) < 3 || !contractID.MatchString(strings.TrimSpace(cells[1])) {
			continue
		}
		hasTest := contractRe.MatchString(line)
		hasPending := strings.Contains(line, "待实现")
		if !hasTest && !hasPending {
			*probs = append(*probs, problem{
				file: covPath, line: fmt.Sprint(lineNo),
				msg: "契约行既没有测试名也没有标注「待实现」",
			})
		}
	}

	codeTests := map[string]bool{}
	err = filepath.WalkDir(".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "bin", "dist", "node_modules":
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, name := range contractRe.FindAllString(string(b), -1) {
			codeTests[name] = true
		}
		return nil
	})
	if err != nil {
		*probs = append(*probs, problem{file: "-", line: "-", msg: "扫描源码失败：" + err.Error()})
		return
	}

	for name := range tableTests {
		if !codeTests[name] {
			*probs = append(*probs, problem{file: covPath, line: "-", msg: "表中测试名在源码中不存在：" + name})
		}
	}
	for name := range codeTests {
		if !tableTests[name] {
			*probs = append(*probs, problem{file: covPath, line: "-", msg: "源码中的契约测试未列入覆盖表：" + name})
		}
	}
}
