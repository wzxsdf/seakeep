// 解析算法以 WHATWG HTML Standard 的 event stream 算法为准（§parsing-an-event-stream
// 与 §dispatchMessage，2026-12-09 核实，见 docs/facts.md）。偏差只有两处，均有意为之：
// 不做 UTF-8 解码（字节级处理，设计 §6.2「不转码」）；不跟踪 retry 的重连间隔
// （那是浏览器 EventSource 的客户端语义，网关不重连）。
package sse

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
)

// DefaultLineLimit 是单行长度上限的默认值：8 MiB（设计 §6.2：避免畸形上游撑爆内存）。
const DefaultLineLimit = 8 << 20

// DefaultFrameLimit 是单帧 data 累积上限的默认值：16 MiB（issue #2，评审 R3）。
// 单行上限管住一行，帧上限管住「无数 data: 行不发空行」的无限累积；
// 取单行的 2 倍：多行拼接是合法形态，配额给足余量。
const DefaultFrameLimit = 16 << 20

// ErrLineTooLong 表示某一行超过长度上限。经 fmt.Errorf 包装返回，用 errors.Is 判断。
// 超限属于协议错误：解析器进入失败态，后续 Feed/Flush 持续返回该错误，
// 不做恢复——畸形上游的字节边界已不可信。
var ErrLineTooLong = errors.New("sse: 单行超过长度上限")

// ErrFrameTooLong 表示单帧内 data 字段的累积超过帧级上限（issue #2，评审 R3）。
// 语义与 ErrLineTooLong 相同：解析器进入失败态，后续调用恒返回此错误。
var ErrFrameTooLong = errors.New("sse: 单帧 data 累积超过上限")

// bomState 的取值：流开头的 BOM 判定尚未完成（BOM 可能被切块拆开，凑满 3 字节才能判定），
// 或已完成判定。
const (
	bomPending = iota
	bomKnown
)

// Event 是一个已完整解析的 SSE 事件。字段一律按原始字节保存：
// 解析器不转码、不校验 UTF-8，Data 里出现 NUL 或非法 UTF-8 都原样保留。
type Event struct {
	// Type 事件类型；上游未声明 event: 时为 "message"（标准分发规则）。
	Type string
	// Data data 字段内容：多个 data: 行按行以 \n 拼接（末尾不含换行符）。
	// 与 Raw 共享同一底层数组的不相交区间（都是自有副本，永久只读安全）；
	// 两段的 cap 各自封死，append 任一段都会另配数组，不会踩到对方。
	Data []byte
	// ID 本事件生效的 last event ID。标准：id 缓冲在空行分发时提交，
	// 且先于「data 为空则抑制」的判定，所以被抑制帧里的 id 对后续事件同样生效。
	ID string
	// Raw 本事件的原始字节：从上一个被分发事件的结尾，到本事件空行的终结符（含）。
	// 其间出现的注释行与被抑制的帧一并保留，因此所有 Raw 依序拼接与原始流逐字节一致；
	// 流尾残余字节（未成帧的部分）不属于任何事件。供零改写转发调试与回放使用。
	Raw []byte
}

// Option 定制 Decoder。
type Option func(*Decoder)

// WithLineLimit 设置单行长度上限（字节数，不含行终结符）。n <= 0 是编程错误，panic。
func WithLineLimit(n int) Option {
	return func(d *Decoder) {
		if n <= 0 {
			panic(fmt.Sprintf("sse: WithLineLimit(%d)：上限必须为正数", n))
		}
		d.lineLimit = n
	}
}

// WithFrameLimit 设置单帧 data 累积上限（字节数，含每行追加的换行符）。
// n <= 0 是编程错误，panic。issue #2 的帧级配额：无数 data: 行不发空行时，
// dataBuf 仍受此上限约束。默认 DefaultFrameLimit。
func WithFrameLimit(n int) Option {
	return func(d *Decoder) {
		if n <= 0 {
			panic(fmt.Sprintf("sse: WithFrameLimit(%d)：上限必须为正数", n))
		}
		d.frameLimit = n
	}
}

// Decoder 把字节流增量地切成完整的 SSE 事件。
//
// 用法：反复 Feed 上游字节并收集返回的完整事件（可能为空）；流结束时调用 Flush，
// 它交付以终结符收尾的最后一次分发，然后丢弃未完成的半帧。出错的解析器进入失败态。
//
// 并发性：Decoder 不是并发安全的。一条上游流只有一个读取方（gateway/core 的流式泵），
// 不加锁是有意为之，转发路径上不值得为它付锁的开销。
type Decoder struct {
	lineLimit  int
	frameLimit int

	// buf 是未消费缓冲：从 rawBase 到扫描点的全部字节。
	// 它同时是下一个事件 Raw 的候选区，所以压缩时只丢已分发的前缀。
	buf       []byte
	rawBase   int // 当前 pending Raw 区域的起点（上一个分发事件的结尾）
	pos       int // 下一个待扫描字节的下标
	lineStart int // 当前行内容的起始下标
	// \r 本身就是完整终结符，但 CRLF 必须算一个。绝大多数情况终结符的下一字节已在
	// 缓冲里、当场判定；仅当 \r 恰好是本批最后一个字节时，CRLF 与否悬而未决，
	// 推迟到下一批首字节（或 Flush）判定——这样 Raw 边界只由流内容决定，与切块方式无关。
	crPos     int  // crPending 时 \r 的下标（行内容为 buf[lineStart:crPos]）
	crPending bool // 上一批以 \r 结尾，等下一批首字节判定 CRLF 还是孤立 \r

	// 流开头的 BOM 判定状态（见 bomPending/bomKnown）。
	bomState int

	dataBuf []byte // data 字段累积缓冲：每行追加值 + '\n'，分发时去掉末尾一个
	typeBuf string // event 字段缓冲：后者覆盖前者（标准为 set 而非 append）
	idBuf   string // id 字段缓冲：分发时提交到 lastID
	lastID  string // 已提交的 last event ID

	err error // 非 nil：失败态，所有后续调用返回它
}

// NewDecoder 构造解析器；不传 Option 时行上限为 DefaultLineLimit。
func NewDecoder(opts ...Option) *Decoder {
	d := &Decoder{lineLimit: DefaultLineLimit, frameLimit: DefaultFrameLimit}
	for _, opt := range opts {
		opt(d)
	}
	return d
}

// Feed 喂入一段字节，返回随之变得完整的事件（可能为空）。chunk 的内容会被复制，
// 调用方可在 Feed 返回后复用其底层数组。单行超限时返回此前已解析的事件与
// 包装过的 ErrLineTooLong，并进入失败态。
func (d *Decoder) Feed(chunk []byte) ([]Event, error) {
	if d.err != nil {
		return nil, d.err
	}
	d.buf = append(d.buf, chunk...)
	// 按块大小预估事件数并封顶：免去翻倍增长的反复拷贝；预估偏差只浪费封顶内的内存
	var events []Event
	// 大块才预分配（评审 R6）：空 chunk 与小块走 append 翻倍即可，去掉恒真守卫下的
	// 超需分配；128 B/事件是基准载荷的实测均值，4096 封顶限制预估偏差的浪费。
	if n := len(chunk) / 128; n >= 16 {
		if n > 4096 {
			n = 4096
		}
		events = make([]Event, 0, n)
	}
	for d.pos < len(d.buf) {
		if d.bomState == bomPending {
			// BOM 只可能在流的最开头（pos==0）。凑不满 3 字节不能判定，等下一批字节。
			if len(d.buf) < 3 {
				break
			}
			d.bomState = bomKnown
			if d.buf[0] == 0xEF && d.buf[1] == 0xBB && d.buf[2] == 0xBF {
				d.pos, d.lineStart = 3, 3 // BOM 字节留在 buf 里，随首个事件的 Raw 交付（字节保真）
				continue                  // 重新过一遍循环条件：流可能恰好只有 BOM
			}
		}
		if d.crPending {
			// 上一批以 \r 结尾：CRLF 与否由本批第一个字节判定；行内容已在 crPos 收尾
			d.crPending = false
			if d.buf[d.pos] == '\n' {
				d.pos = d.crPos + 2
			} else {
				d.pos = d.crPos + 1
			}
			if ev, ok := d.handleLine(d.buf[d.lineStart:d.crPos], d.pos); ok {
				events = append(events, ev)
			}
			if d.err != nil { // 帧配额超限在 handleLine 内置失败态
				return normalize(events), d.err
			}
			d.lineStart = d.pos
			continue
		}
		// 1) 成段跳过内容字节，定位下一个行终结符（nextTerminator 单遍、8 字节一批）。
		// 2) 行长核对：语义与逐字节核对一致——超限在到达第 limit+1 个字节处报错。
		i := d.pos + nextTerminator(d.buf[d.pos:])
		if i-d.lineStart > d.lineLimit {
			d.err = fmt.Errorf("sse: 单行 %d 字节，超过上限 %d：%w", i-d.lineStart, d.lineLimit, ErrLineTooLong)
			return normalize(events), d.err
		}
		if i == len(d.buf) {
			d.pos = i // 本批没有终结符：当前行未完，等下一批
			break
		}
		// 3) 处理终结符：\n；\r\n 算一个；孤立 \r 只算 \r 自己
		if d.buf[i] == '\n' {
			d.pos = i + 1
		} else if i+1 < len(d.buf) {
			if d.buf[i+1] == '\n' {
				d.pos = i + 2
			} else {
				d.pos = i + 1
			}
		} else {
			// \r 是本批最后一个字节：是 CRLF 还是孤立 \r 悬而未决。推迟到下一批首字节
			// （或 Flush）判定，让 Raw 边界只由流内容决定，与切块方式无关。
			d.crPos = i
			d.crPending = true
			d.pos = i + 1
			break
		}
		if ev, ok := d.handleLine(d.buf[d.lineStart:i], d.pos); ok {
			events = append(events, ev)
		}
		if d.err != nil { // 帧配额超限在 handleLine 内置失败态
			return normalize(events), d.err
		}
		d.lineStart = d.pos
	}
	d.compact()
	return normalize(events), nil
}

// normalize 把空结果统一为 nil：调用方拿到的事件切片要么有内容要么是 nil，
// 不出现「非 nil 的空」这种依赖分配路径的形态（切块对照测试依赖这一致性）。
func normalize(events []Event) []Event {
	if len(events) == 0 {
		return nil
	}
	return events
}

// Flush 在流结束时调用。标准只要求 EOF 丢弃 pending（未终结的数据），所以：
// 以孤立 \r 收尾的最后一行仍按完整行处理（可能触发分发）；真正的半帧
// （未终结的行与已积累的 data/type/id 缓冲）在此丢弃。调用后解析器回到干净状态，
// 可继续用于下一份数据，后续事件的 Raw 从 Flush 点重新开始。
func (d *Decoder) Flush() ([]Event, error) {
	if d.err != nil {
		return nil, d.err
	}
	var events []Event
	// 复位 BOM 判定（评审 R7）：Flush 承诺回到干净状态——下一份数据是新流，
	// 其开头的 BOM 按标准重新判定；残余字节已随半帧丢弃，不参与新判定。
	d.bomState = bomPending
	if d.crPending {
		line := d.buf[d.lineStart:d.crPos]
		d.crPending = false
		if ev, ok := d.handleLine(line, d.crPos+1); ok {
			events = append(events, ev)
		}
		if d.err != nil {
			return normalize(events), d.err
		}
	}
	d.buf = d.buf[:0]
	d.rawBase, d.pos, d.lineStart = 0, 0, 0
	d.dataBuf = d.dataBuf[:0]
	d.typeBuf, d.idBuf = "", ""
	return events, nil
}

// compact 丢弃已分发事件占用的前缀。其后的字节（注释、被抑制帧、当前半行）
// 仍是下一个事件 Raw 的一部分，必须保留；各下标同步平移。
func (d *Decoder) compact() {
	c := d.rawBase
	if c == 0 {
		return
	}
	n := copy(d.buf, d.buf[c:])
	d.buf = d.buf[:n]
	d.pos -= c
	d.lineStart -= c
	if d.crPending {
		d.crPos -= c
	}
	d.rawBase = 0
}

// nextTerminator 返回 rest 中第一个 \r 或 \n 的下标；两者都不存在时返回 len(rest)。
// 单遍扫描：8 字节一批用位技巧探测目标字节，避免「两种终结符各扫一遍」在
// 单一终结符的流上退化成 O(行数×缓冲长)。
func nextTerminator(rest []byte) int {
	i := 0
	for len(rest)-i >= 8 {
		x := binary.LittleEndian.Uint64(rest[i:])
		if hasByte(x, 0x0A) || hasByte(x, 0x0D) {
			break
		}
		i += 8
	}
	for ; i < len(rest); i++ {
		if rest[i] == '\r' || rest[i] == '\n' {
			break
		}
	}
	return i
}

// hasByte 判断 8 字节字 x 里是否含字节 b：先异或把 b 变成零字节，再用经典
// haszero 位技巧（(y-lo) & ^y & hi）。判「有」没有假阴性；假阳性只会落回
// 逐字节尾扫，不影响正确性。
func hasByte(x uint64, b byte) bool {
	y := x ^ uint64(b)*0x0101010101010101
	return (y-0x0101010101010101)&^y&0x8080808080808080 != 0
}

// handleLine 处理一行（不含终结符）。rawEnd 是「终结符之后」的 buf 下标，
// 分发事件时 Raw 截到这里——CRLF 时已含完整两个字节。ok=true 表示产生了完整事件。
func (d *Decoder) handleLine(line []byte, rawEnd int) (Event, bool) {
	if len(line) == 0 {
		return d.dispatch(rawEnd)
	}
	if line[0] == ':' {
		return Event{}, false // 注释行：忽略。保活注释是上游刻意的正规用法（设计 C4 同源需求）
	}
	var name, value []byte
	hasColon := false
	if i := bytes.IndexByte(line, ':'); i >= 0 {
		name, value, hasColon = line[:i], line[i+1:], true
	} else {
		name = line
	}
	if hasColon && len(value) > 0 && value[0] == ' ' {
		value = value[1:] // 标准只剥一个前导空格
	}
	switch string(name) {
	case "event":
		// 相同值不重新分配：连续事件的类型串大多不变，比较走无分配的 memcmp
		if string(value) != d.typeBuf {
			d.typeBuf = string(value)
		}
	case "data":
		d.dataBuf = append(d.dataBuf, value...)
		d.dataBuf = append(d.dataBuf, '\n')
		// 帧级配额（issue #2）：无数 data: 行不发空行时，dataBuf 仍必须有界
		// （AGENTS：禁止无上限缓冲）。判定在追加之后——恰好等于上限放行，超限失败。
		if len(d.dataBuf) > d.frameLimit {
			d.err = fmt.Errorf("sse: 单帧 data %d 字节，超过上限 %d：%w",
				len(d.dataBuf), d.frameLimit, ErrFrameTooLong)
		}
	case "id":
		if bytes.IndexByte(value, 0) < 0 && string(value) != d.idBuf { // 含 NUL 的 id 行整体忽略（标准）
			d.idBuf = string(value)
		}
	default:
		// retry 与未知字段忽略。开放集合：未知字段不报错，上游加字段不破坏解析（契约 C5 的同源思路）
	}
	return Event{}, false
}

// dispatch 处理空行（标准「Dispatching the event」）：先提交 id 缓冲，再判 data——
// data 为空则抑制本帧（清 typeBuf 但 lastID 已更新）；否则去掉 data 末尾一个
// '\n' 后交付。Raw 从 rawBase 起复制，保证与原始流逐字节一致。
func (d *Decoder) dispatch(rawEnd int) (Event, bool) {
	d.lastID = d.idBuf
	if len(d.dataBuf) == 0 {
		d.typeBuf = ""
		return Event{}, false
	}
	data := d.dataBuf
	if data[len(data)-1] == '\n' {
		data = data[:len(data)-1]
	}
	typ := d.typeBuf
	if typ == "" {
		typ = "message"
	}
	// Raw 与 Data 合并成一次分配的两个不相交区间：每事件对象数减半，
	// 分配与 GC 扫描随之减半（profile 显示这两者是主要开销）。
	rawLen := rawEnd - d.rawBase
	dst := make([]byte, 0, rawLen+len(data))
	dst = append(dst, d.buf[d.rawBase:rawEnd]...)
	raw := dst[:rawLen:rawLen]
	dataCopy := append(dst[rawLen:rawLen], data...)
	d.rawBase = rawEnd
	d.dataBuf = d.dataBuf[:0]
	d.typeBuf = ""
	return Event{Type: typ, Data: dataCopy, ID: d.lastID, Raw: raw}, true
}
