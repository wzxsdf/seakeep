package sse

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"

	"go.uber.org/goleak"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m) // 与 cli 包同一模式：测试不留 goroutine
}

// expEvent 是期望事件。raw 必填：被分发事件的 Raw 至少包含空行终结符，永不为空，
// 所以空字符串表达不了「不关心」，正好逼着每条用例把 Raw 期望写全（验收第 4 条）。
type expEvent struct {
	typ  string
	data string
	id   string
	raw  string
}

// feedAll 一次性喂入并以 Flush 收尾，返回全部事件。
func feedAll(t *testing.T, d *Decoder, input []byte) []Event {
	t.Helper()
	got, err := d.Feed(input)
	if err != nil {
		t.Fatalf("Feed 不应报错：%v", err)
	}
	rest, err := d.Flush()
	if err != nil {
		t.Fatalf("Flush 不应报错：%v", err)
	}
	return append(got, rest...)
}

func assertEvents(t *testing.T, want []expEvent, got []Event) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("事件数不符：want %d，got %d（%#v）", len(want), len(got), got)
	}
	for i := range want {
		w, g := want[i], got[i]
		if g.Type != w.typ || string(g.Data) != w.data || g.ID != w.id || string(g.Raw) != w.raw {
			t.Fatalf("事件 #%d 不符：\nwant %+v\ngot  %+v", i, w, g)
		}
	}
}

// TestDecoder_Framing 覆盖 WHATWG 解析算法的每类行为（验收第 1 条）。
// 期望值全部按标准逐步推演，不能凭直觉改：每条语义都有对应的标准步骤。
func TestDecoder_Framing(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []expEvent
	}{
		{
			name: "单事件data字段",
			in:   "data: hello\n\n",
			want: []expEvent{{typ: "message", data: "hello", raw: "data: hello\n\n"}},
		},
		{
			name: "event字段设定类型",
			in:   "event: ping\ndata: {}\n\n",
			want: []expEvent{{typ: "ping", data: "{}", raw: "event: ping\ndata: {}\n\n"}},
		},
		{
			name: "data多行以换行拼接",
			in:   "data: a\ndata: b\n\n",
			want: []expEvent{{typ: "message", data: "a\nb", raw: "data: a\ndata: b\n\n"}},
		},
		{
			name: "注释行被忽略但保留在Raw",
			in:   ": keep-alive\ndata: x\n\n",
			want: []expEvent{{typ: "message", data: "x", raw: ": keep-alive\ndata: x\n\n"}},
		},
		{
			// 分发只发生在空行；其后多余空行 data 为空，被抑制，不产生事件。
			name: "空行分帧且多余空行不产生事件",
			in:   "data: x\n\n\n\n",
			want: []expEvent{{typ: "message", data: "x", raw: "data: x\n\n"}},
		},
		{
			name: "CRLF行结尾",
			in:   "data: a\r\n\r\n",
			want: []expEvent{{typ: "message", data: "a", raw: "data: a\r\n\r\n"}},
		},
		{
			name: "孤立CR行结尾",
			in:   "data: a\r\r",
			want: []expEvent{{typ: "message", data: "a", raw: "data: a\r\r"}},
		},
		{
			name: "三种行结尾混用",
			in:   "data: a\r\ndata: b\ndata: c\r\r",
			want: []expEvent{{typ: "message", data: "a\nb\nc", raw: "data: a\r\ndata: b\ndata: c\r\r"}},
		},
		{
			// 标准：data 缓冲为 "\n"（非空）→ 通过判空 → 去掉末尾 \n → 分发 data 为 "" 的事件。
			name: "data空值行产生空数据事件",
			in:   "data:\n\n",
			want: []expEvent{{typ: "message", data: "", raw: "data:\n\n"}},
		},
		{
			// 空 data: 行在拼接结果里占一个空行位置。
			name: "data空值行在拼接中占空行",
			in:   "data: a\ndata:\ndata: b\n\n",
			want: []expEvent{{typ: "message", data: "a\n\nb", raw: "data: a\ndata:\ndata: b\n\n"}},
		},
		{
			name: "无data的帧被抑制",
			in:   "event: ping\n\n",
			want: nil,
		},
		{
			// 标准无冒号行整行作字段名、空值 → 未知字段 → 忽略。
			name: "无冒号的裸行被忽略",
			in:   "hello\ndata: x\n\n",
			want: []expEvent{{typ: "message", data: "x", raw: "hello\ndata: x\n\n"}},
		},
		{
			name: "未知字段被忽略",
			in:   "foo: bar\ndata: x\n\n",
			want: []expEvent{{typ: "message", data: "x", raw: "foo: bar\ndata: x\n\n"}},
		},
		{
			// 标准只剥一个前导空格，第二个空格属于值。
			name: "字段值只剥一个前导空格",
			in:   "data:  x\n\n",
			want: []expEvent{{typ: "message", data: " x", raw: "data:  x\n\n"}},
		},
		{
			name: "event字段最后者胜出",
			in:   "event: a\nevent: b\ndata: x\n\n",
			want: []expEvent{{typ: "b", data: "x", raw: "event: a\nevent: b\ndata: x\n\n"}},
		},
		{
			name: "event空值回退message",
			in:   "event: a\nevent:\ndata: x\n\n",
			want: []expEvent{{typ: "message", data: "x", raw: "event: a\nevent:\ndata: x\n\n"}},
		},
		{
			name: "id字段生效",
			in:   "id: 42\ndata: x\n\n",
			want: []expEvent{{typ: "message", data: "x", id: "42", raw: "id: 42\ndata: x\n\n"}},
		},
		{
			// 标准含 NUL 的 id 行整体忽略。
			name: "id含NUL则该行忽略",
			in:   "id: a\x00b\ndata: x\n\n",
			want: []expEvent{{typ: "message", data: "x", raw: "id: a\x00b\ndata: x\n\n"}},
		},
		{
			name: "id空值重置",
			in:   "id: 1\ndata: a\n\nid:\ndata: b\n\n",
			want: []expEvent{
				{typ: "message", data: "a", id: "1", raw: "id: 1\ndata: a\n\n"},
				{typ: "message", data: "b", raw: "id:\ndata: b\n\n"},
			},
		},
		{
			// 标准：id 缓冲在空行分发时先提交（先于 data 判空），所以被抑制的帧也生效。
			name: "被抑制帧的id对下一事件生效",
			in:   "id: 7\n\ndata: x\n\n",
			want: []expEvent{{typ: "message", data: "x", id: "7", raw: "id: 7\n\ndata: x\n\n"}},
		},
		{
			name: "retry字段忽略",
			in:   "retry: 5000\ndata: x\n\n",
			want: []expEvent{{typ: "message", data: "x", raw: "retry: 5000\ndata: x\n\n"}},
		},
		{
			name: "retry非数字也忽略",
			in:   "retry: abc\ndata: x\n\n",
			want: []expEvent{{typ: "message", data: "x", raw: "retry: abc\ndata: x\n\n"}},
		},
		{
			// 标准剥离流开头一个 UTF-8 BOM；Raw 按字节保真，BOM 留在首个事件的 Raw 里。
			name: "流开头BOM被剥离且保留在Raw",
			in:   "\xEF\xBB\xBFdata: x\n\n",
			want: []expEvent{{typ: "message", data: "x", raw: "\xEF\xBB\xBFdata: x\n\n"}},
		},
		{
			// 解析器不转码不校验 UTF-8：NUL 等字节按原样保留（只有 id 字段拒绝 NUL）。
			name: "data含NUL按字节保留",
			in:   "data: a\x00b\n\n",
			want: []expEvent{{typ: "message", data: "a\x00b", raw: "data: a\x00b\n\n"}},
		},
		{
			name: "一次喂入多个事件",
			in:   "data: 1\n\ndata: 2\n\n",
			want: []expEvent{
				{typ: "message", data: "1", raw: "data: 1\n\n"},
				{typ: "message", data: "2", raw: "data: 2\n\n"},
			},
		},
		{
			name: "空输入无事件",
			in:   "",
			want: nil,
		},
		{
			name: "只有空行无事件",
			in:   "\n\n",
			want: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertEvents(t, tt.want, feedAll(t, NewDecoder(), []byte(tt.in)))
		})
	}
}

// TestDecoder_RawReconstructsStream 验收第 4 条：Raw 覆盖注释行与被抑制的帧，
// 且所有 Raw 依序拼接与原始流逐字节一致（字节保真）。
func TestDecoder_RawReconstructsStream(t *testing.T) {
	in := ": c1\nevent: ghost\n\ndata: x\n\n: c2\ndata: y\n\n"
	got := feedAll(t, NewDecoder(), []byte(in))
	assertEvents(t, []expEvent{
		{typ: "message", data: "x", raw: ": c1\nevent: ghost\n\ndata: x\n\n"},
		{typ: "message", data: "y", raw: ": c2\ndata: y\n\n"},
	}, got)
	var b strings.Builder
	for _, ev := range got {
		b.Write(ev.Raw)
	}
	if b.String() != in {
		t.Fatalf("Raw 拼接应还原原始流：\nwant %q\ngot  %q", in, b.String())
	}
}

// TestDecoder_LineLimit 验收第 1 条：单行超限返回明确错误（errors.Is 可判），
// 超限前已解析的事件仍然返回；此后解析器进入失败态（设计 §6.2：协议错误并中止）。
func TestDecoder_LineLimit(t *testing.T) {
	// 边界：恰好等于上限不算超限
	d := NewDecoder(WithLineLimit(16))
	if _, err := d.Feed([]byte("abcdef0123456789\n\n")); err != nil {
		t.Fatalf("恰好等于上限不应报错：%v", err)
	}

	d2 := NewDecoder(WithLineLimit(16))
	in := "data: ok\n\n" + strings.Repeat("x", 17) + "\n\n"
	got, err := d2.Feed([]byte(in))
	if len(got) != 1 {
		t.Fatalf("超限前已解析的事件应随错误一起返回，got %d 个", len(got))
	}
	if !errors.Is(err, ErrLineTooLong) {
		t.Fatalf("应为 ErrLineTooLong，got %v", err)
	}

	// 失败态：后续调用持续报同一个错误，不再产生事件
	got2, err2 := d2.Feed([]byte("data: y\n\n"))
	if got2 != nil || !errors.Is(err2, ErrLineTooLong) {
		t.Fatalf("失败态下 Feed 应返回 nil 与 ErrLineTooLong，got (%#v, %v)", got2, err2)
	}
	if _, err3 := d2.Flush(); !errors.Is(err3, ErrLineTooLong) {
		t.Fatalf("失败态下 Flush 应返回 ErrLineTooLong，got %v", err3)
	}
}

// TestDecoder_LineLimitBoundary8MiB 锁住默认上限：恰好 8 MiB 通过，8 MiB+1 超限。
func TestDecoder_LineLimitBoundary8MiB(t *testing.T) {
	d := NewDecoder()
	if _, err := d.Feed([]byte(strings.Repeat("a", DefaultLineLimit) + "\n\n")); err != nil {
		t.Fatalf("恰好默认上限不应报错：%v", err)
	}
	d2 := NewDecoder()
	_, err := d2.Feed([]byte(strings.Repeat("a", DefaultLineLimit+1) + "\n\n"))
	if !errors.Is(err, ErrLineTooLong) {
		t.Fatalf("默认上限 +1 应返回 ErrLineTooLong，got %v", err)
	}
}

// TestDecoder_ChunkedInvariance 验收第 1 条的粘包拆包要求：同一输入按 1 字节、
// 按任意切分喂入，事件序列（含 Raw）必须与整块喂入一致。
func TestDecoder_ChunkedInvariance(t *testing.T) {
	fixed := []string{
		// BOM + CRLF：切块可能落在 BOM 中间或 CRLF 中间
		"\xEF\xBB\xBFdata: a\r\n\r\ndata: b\n\n",
		// 混合行结尾、注释、被抑制帧、id、孤立 CR 收尾
		"data: 1\n\ndata: 2\r\n\r\n: comment\n\nevent: ghost\n\nid: 9\ndata: z\r\r",
		"data:\r\ndata: x\r\n\r\n\r\n\r",
	}
	for i, in := range fixed {
		input := []byte(in)
		want := feedAll(t, NewDecoder(), input)

		got := feedChunked(t, input, func(int) int { return 1 })
		if !reflect.DeepEqual(want, got) {
			t.Fatalf("fixed[%d] 逐字节喂入与整块不一致：\nwant %#v\ngot  %#v", i, want, got)
		}
		// 穷举每一个单切分点（确定性覆盖所有 CRLF/BOM 跨块组合）
		for at := 1; at < len(input); at++ {
			got := feedTwoParts(t, input, at)
			if !reflect.DeepEqual(want, got) {
				t.Fatalf("fixed[%d] 在 %d 处切块与整块不一致：\nwant %#v\ngot  %#v", i, at, want, got)
			}
		}
	}

	// 随机流 + 随机切块。固定种子保证确定性；testutil 的 Rand 接口随 T3.1 落地后迁移过去。
	r := rand.New(rand.NewSource(20261209))
	for round := 0; round < 200; round++ {
		input := randomStream(r)
		want := feedAll(t, NewDecoder(), input)
		got := feedChunked(t, input, func(int) int { return 1 + r.Intn(5) })
		if !reflect.DeepEqual(want, got) {
			t.Fatalf("round %d 随机切块与整块不一致，输入 %q：\nwant %#v\ngot  %#v",
				round, input, want, got)
		}
	}
}

func feedChunked(t *testing.T, input []byte, sizeAt func(pos int) int) []Event {
	t.Helper()
	d := NewDecoder()
	var all []Event
	for pos := 0; pos < len(input); {
		size := sizeAt(pos)
		if size > len(input)-pos {
			size = len(input) - pos
		}
		got, err := d.Feed(input[pos : pos+size])
		if err != nil {
			t.Fatalf("Feed 不应报错：%v", err)
		}
		all = append(all, got...)
		pos += size
	}
	rest, err := d.Flush()
	if err != nil {
		t.Fatalf("Flush 不应报错：%v", err)
	}
	return append(all, rest...)
}

func feedTwoParts(t *testing.T, input []byte, at int) []Event {
	t.Helper()
	d := NewDecoder()
	var all []Event
	for _, part := range [][]byte{input[:at], input[at:]} {
		got, err := d.Feed(part)
		if err != nil {
			t.Fatalf("Feed 不应报错：%v", err)
		}
		all = append(all, got...)
	}
	rest, err := d.Flush()
	if err != nil {
		t.Fatalf("Flush 不应报错：%v", err)
	}
	return append(all, rest...)
}

// randomStream 用随机片段拼一条流：覆盖三种行结尾、注释、被抑制帧、空 data 事件、
// id、retry、未知字段、未终结的半行与 BOM 开头。
func randomStream(r *rand.Rand) []byte {
	var b bytes.Buffer
	if r.Intn(4) == 0 {
		b.WriteString("\xEF\xBB\xBF")
	}
	for n := r.Intn(8) + 1; n > 0; n-- {
		b.WriteString(randomFragment(r))
	}
	return b.Bytes()
}

func randomFragment(r *rand.Rand) string {
	n := r.Intn(1000)
	switch r.Intn(10) {
	case 0:
		return fmt.Sprintf("data: n%d\n\n", n)
	case 1:
		return fmt.Sprintf("event: ping\r\ndata: {\"n\":%d}\r\n\r\n", n)
	case 2:
		return fmt.Sprintf(": keep-alive %d\n\n", n)
	case 3:
		return "event: ghost\n\n" // 无 data：整帧被抑制
	case 4:
		return fmt.Sprintf("id: %d\n\n", n) // 被抑制但提交 last event ID
	case 5:
		return "data:\n\n" // 空数据事件
	case 6:
		return fmt.Sprintf("data: c%d\r\r", n) // 孤立 \r 分帧
	case 7:
		// retry/未知字段 + 未终结的半行（下一片段续在同行，或由 Flush 丢弃）
		return fmt.Sprintf("retry: %d\nunknown%d: v", n, n%97)
	case 8:
		return "\n\n"
	default:
		return fmt.Sprintf("data: s%d\ndata: t%d\n\n", n, n)
	}
}

// TestDecoder_FlushDiscardsHalfFrame 验收第 5 条：EOF 时 Flush 丢弃半帧，
// 且丢弃的字节不得混入后续事件的 Raw；调用后解析器从新行继续可用。
func TestDecoder_FlushDiscardsHalfFrame(t *testing.T) {
	d := NewDecoder()
	got, err := d.Feed([]byte("data: half"))
	if err != nil || len(got) != 0 {
		t.Fatalf("半帧不应产生事件：got (%#v, %v)", got, err)
	}
	rest, err := d.Flush()
	if err != nil || len(rest) != 0 {
		t.Fatalf("Flush 应丢弃半帧：got (%#v, %v)", rest, err)
	}
	got2, err := d.Feed([]byte("data: x\n\n"))
	if err != nil {
		t.Fatalf("Flush 后应可继续使用：%v", err)
	}
	assertEvents(t, []expEvent{{typ: "message", data: "x", raw: "data: x\n\n"}}, got2)
}

// TestDecoder_FlushDeliversCRBlankLine 孤立 \r 已完整终结空行（不是半帧）：
// Flush 必须交付该分发，而不是丢弃（标准：EOF 只丢弃 pending，即未终结的数据）。
func TestDecoder_FlushDeliversCRBlankLine(t *testing.T) {
	d := NewDecoder()
	got, err := d.Feed([]byte("data: x\n\r"))
	if err != nil || len(got) != 0 {
		t.Fatalf("\\r 后无字节，分发应等下一字节：got (%#v, %v)", got, err)
	}
	rest, err := d.Flush()
	if err != nil {
		t.Fatalf("Flush 不应报错：%v", err)
	}
	assertEvents(t, []expEvent{{typ: "message", data: "x", raw: "data: x\n\r"}}, rest)
}

// TestDecoder_LineLimitWithoutTerminator 评审 R5：无终结符的超限行同样要在缓冲阶段
// 报错并进入失败态，不能等行结束才核对（此前该防御路径只有 fuzz 隐式覆盖）。
func TestDecoder_LineLimitWithoutTerminator(t *testing.T) {
	d := NewDecoder()
	got, err := d.Feed([]byte(strings.Repeat("a", DefaultLineLimit+1)))
	if len(got) != 0 || !errors.Is(err, ErrLineTooLong) {
		t.Fatalf("无终结符超限行应报 ErrLineTooLong，got (%#v, %v)", got, err)
	}
	if _, err := d.Flush(); !errors.Is(err, ErrLineTooLong) {
		t.Fatalf("失败态下 Flush 应持续报错，got %v", err)
	}
}

// TestDecoder_FlushRearmsBOMForNextStream 评审 R7：Flush 承诺「回到干净状态，可继续
// 用于下一份数据」——新流开头的 BOM 必须重新按标准剥离，而不是沿用上一流的判定结果。
func TestDecoder_FlushRearmsBOMForNextStream(t *testing.T) {
	d := NewDecoder()
	assertEvents(t, []expEvent{{typ: "message", data: "x", raw: "data: x\n\n"}},
		feedAll(t, d, []byte("data: x\n\n")))
	assertEvents(t, []expEvent{{typ: "message", data: "y", raw: "\xEF\xBB\xBFdata: y\n\n"}},
		feedAll(t, d, []byte("\xEF\xBB\xBFdata: y\n\n")))
}

// TestNextTerminator_MatchesNaiveScan 评审 R8：手写位技巧扫描与朴素逐字节扫描差分。
// 切块不变性测试的两条路径共用同一实现，hasByte 若有假阴性两者同错，只有对照能抓出。
func TestNextTerminator_MatchesNaiveScan(t *testing.T) {
	naive := func(rest []byte) int {
		for i := range rest {
			if rest[i] == '\r' || rest[i] == '\n' {
				return i
			}
		}
		return len(rest)
	}
	fixed := []string{
		"", "a", "ab\rcd", // 尾扫与空缓冲
		"abcdefg", "abcdefgh", "abcdefghi", // 8 字节批边界两侧
		"\r", "\n", "\r\n", "\n\r", "\r\r", "\n\n", // 首字节即终结符及其组合
		strings.Repeat("x", 64), strings.Repeat("x", 63) + "\n", "\r" + strings.Repeat("x", 63),
	}
	for i, s := range fixed {
		if got, want := nextTerminator([]byte(s)), naive([]byte(s)); got != want {
			t.Fatalf("fixed[%d] %q：nextTerminator=%d，朴素扫描=%d", i, s, got, want)
		}
	}
	// 固定种子随机缓冲：不同终结符密度 + 任意字节（含被当作数据的 \r \n）。
	// testutil 的 Rand 接口随 T3.1 落地后迁移（评审 R2 同源挂账）。
	r := rand.New(rand.NewSource(20261209))
	for round := 0; round < 2000; round++ {
		buf := make([]byte, r.Intn(64))
		for j := range buf {
			switch r.Intn(10) {
			case 0:
				buf[j] = '\r'
			case 1:
				buf[j] = '\n'
			default:
				buf[j] = byte(r.Intn(256))
			}
		}
		if got, want := nextTerminator(buf), naive(buf); got != want {
			t.Fatalf("round %d 缓冲 %q：nextTerminator=%d，朴素扫描=%d", round, buf, got, want)
		}
	}
}

// TestDecoder_FlushDeliversCompleteFrames 前面的帧已完整，Flush 只丢最后的半帧。
func TestDecoder_FlushDeliversCompleteFrames(t *testing.T) {
	d := NewDecoder()
	got, err := d.Feed([]byte("data: a\n\ndata: b"))
	if err != nil || len(got) != 1 {
		t.Fatalf("完整帧应已在 Feed 交付：got (%#v, %v)", got, err)
	}
	rest, err := d.Flush()
	if err != nil || len(rest) != 0 {
		t.Fatalf("半帧应被丢弃：got (%#v, %v)", rest, err)
	}
}

// dataFrame 构造单 data 行的帧：data 累积 = n+1（值 + 换行），分发后 Data = n 字节。
func dataFrame(n int) []byte {
	return []byte("data: " + strings.Repeat("x", n) + "\n\n")
}

// TestDecoder_FrameLimit 是 issue #2（评审 R3）的验收：帧级 data 配额。
// 语义与行上限对齐——恰好等于上限放行，超 1 字节进入失败态且恒败。
func TestDecoder_FrameLimit(t *testing.T) {
	cases := []struct {
		name       string
		frameLimit int
		input      []byte
		wantErr    error
		wantData   string // 无错时最后一个事件的 Data
	}{
		{"恰好等于帧上限放行", 64, dataFrame(63), nil, strings.Repeat("x", 63)},
		{"超限一字节失败", 64, dataFrame(64), ErrFrameTooLong, ""},
		{"多行累加超限", 64, append([]byte("data: "+strings.Repeat("x", 40)+"\n"), []byte("data: "+strings.Repeat("y", 40)+"\n\n")...), ErrFrameTooLong, ""},
		{"多帧各自恰好不累计", 64, append(dataFrame(63), dataFrame(63)...), nil, strings.Repeat("x", 63)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := NewDecoder(WithFrameLimit(tc.frameLimit))
			evs, err := d.Feed(tc.input)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				// 失败态保持：后续任何 Feed 恒返回同一错误
				if _, err2 := d.Feed([]byte("data: y\n\n")); !errors.Is(err2, tc.wantErr) {
					t.Fatalf("失败态未保持: %v", err2)
				}
				if _, err3 := d.Flush(); !errors.Is(err3, tc.wantErr) {
					t.Fatalf("失败态未保持（Flush）: %v", err3)
				}
				return
			}
			if err != nil {
				t.Fatalf("意外失败: %v", err)
			}
			if n := len(evs); n == 0 || string(evs[n-1].Data) != tc.wantData {
				t.Fatalf("最后事件 Data = %q, want %q", evs, tc.wantData)
			}
		})
	}
}

func TestDecoder_FrameLimitDefaultsAndOptions(t *testing.T) {
	if got := NewDecoder().frameLimit; got != DefaultFrameLimit {
		t.Fatalf("默认帧上限 = %d, want %d", got, DefaultFrameLimit)
	}
	if DefaultFrameLimit != 16<<20 {
		t.Fatalf("DefaultFrameLimit = %d, want 16 MiB（2 倍单行上限，任务包口径）", DefaultFrameLimit)
	}
	if got := NewDecoder(WithFrameLimit(1024)).frameLimit; got != 1024 {
		t.Fatalf("WithFrameLimit 未生效: %d", got)
	}
}

func TestDecoder_FrameLimitAcrossChunks(t *testing.T) {
	// 跨 Feed 分块的同一超限帧必须同样失败（切块不变性的错误路径面）。
	frame := dataFrame(64) // 上限 64，累积 65 > 64
	d := NewDecoder(WithFrameLimit(64))
	var err error
	for i := 0; i < len(frame) && err == nil; i++ {
		_, err = d.Feed(frame[i : i+1])
	}
	if !errors.Is(err, ErrFrameTooLong) {
		t.Fatalf("分块喂入时 err = %v, want ErrFrameTooLong", err)
	}
	// 对照：同一帧、恰好上限（累积 65 == 上限 65）、同样逐字节切块 → 正常交付
	d2 := NewDecoder(WithFrameLimit(65))
	var evs []Event
	for i := 0; i < len(frame); i++ {
		got, ferr := d2.Feed(frame[i : i+1])
		if ferr != nil {
			t.Fatalf("恰好等于上限时意外失败: %v", ferr)
		}
		evs = append(evs, got...)
	}
	rest, err := d2.Flush() // 完整帧已在 Feed 内分发，Flush 应无残余
	if err != nil || len(rest) != 0 || len(evs) != 1 || string(evs[0].Data) != strings.Repeat("x", 64) {
		t.Fatalf("恰好上限应交付完整事件: (evs=%v, rest=%v, err=%v)", evs, rest, err)
	}
}
