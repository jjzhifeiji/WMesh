// 预置焊接参数模版和示教器口径对齐：套模版前后，示教器读到的工艺参数必须一样。
package contenttpl

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// padNums 示教器 ProcessJson.decode 读的顶层数值键和缺省值。
var padNums = map[string]float64{
	"current": 170, "voltage": 20, "speed": 10,
	"startArcTime": 400, "endArcTime": 400,
	"startArcCurrent": 180, "endArcCurrent": 160,
	"startArcVoltage": 20, "endArcVoltage": 20,
	"leadAngle": 0, "startLeadAngle": 0, "endLeadAngle": 0,
}

// padOscNums 示教器读的摆动数值键和缺省值。
var padOscNums = map[string]float64{
	"frequency": 5, "amplitude": 1,
	"leftStopTime": 100, "rightStopTime": 100,
	"leftSideLength": 1, "rightSideLength": 1,
	"zeroTime": 20, "callbackRatio": 10,
	"azimuth": 0, "inclination": 0,
}

// padOscStrs 示教器读的摆动文本键和缺省值。
var padOscStrs = map[string]string{
	"type": "无摆动", "waitTime": "不包括", "positionWait": "等待时间内位置继续移动",
}

// padContent 照示教器 JsonPrimitive.content 取标量的字面；对象、数组和缺键都算没有。
func padContent(obj map[string]any, key string) (string, bool) {
	// 键不在就没有。
	v, ok := obj[key]
	// 缺键用缺省。
	if !ok {
		return "", false
	}
	// 按标量种类取字面。
	switch x := v.(type) {
	// 空值在示教器里字面是 null。
	case nil:
		return "null", true
	// 文本原样。
	case string:
		return x, true
	// 数字用原文里的写法。
	case json.Number:
		// 取数字原文。
		return x.String(), true
	// 布尔取字面。
	case bool:
		// 收成 true / false。
		return strconv.FormatBool(x), true
	// 对象和数组不是标量。
	default:
		return "", false
	}
}

// padNum 照示教器 num：字面收不成数字就用缺省。
func padNum(obj map[string]any, key string, def float64) float64 {
	// 取标量字面。
	s, ok := padContent(obj, key)
	// 不是标量用缺省。
	if !ok {
		return def
	}
	// 收成数字。
	n, err := strconv.ParseFloat(s, 64)
	// 收不成用缺省。
	if err != nil {
		return def
	}
	return n
}

// padStr 照示教器 str：空白用缺省。
func padStr(obj map[string]any, key, def string) string {
	// 取标量字面。
	s, ok := padContent(obj, key)
	// 不是标量或空白用缺省。
	if !ok || strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

// padOffset 偏移示教器按文本存、用时转数字（转不成当 0），这里比用时的数。
func padOffset(obj map[string]any, key string) float64 {
	// 先照文本读，缺省 "0"。
	n, err := strconv.ParseFloat(strings.TrimSpace(padStr(obj, key, "0")), 64)
	// 转不成当 0。
	if err != nil {
		return 0
	}
	return n
}

// padView 照示教器缺省口径把一份工艺正文解读成它实际用的参数。
func padView(t *testing.T, content []byte) map[string]any {
	// 这是辅助函数，报错行号算在调用方。
	t.Helper()
	// 数字保留原文写法，和示教器取字面一致。
	dec := json.NewDecoder(strings.NewReader(string(content)))
	// 打开保留数字原文。
	dec.UseNumber()
	// 准备接正文对象。
	var obj map[string]any
	// 解不开就停住。
	if err := dec.Decode(&obj); err != nil {
		// 报出正文。
		t.Fatalf("decode %s: %v", content, err)
	}
	// 攒下示教器读到的值。
	out := map[string]any{"name": padStr(obj, "name", "默认工艺")}
	// 三个偏移。
	for _, k := range []string{"offsetX", "offsetY", "offsetZ"} {
		// 记下用时的数。
		out[k] = padOffset(obj, k)
	}
	// 顶层数值。
	for k, def := range padNums {
		// 记下读到的数。
		out[k] = padNum(obj, k, def)
	}
	// 摆动不是对象就整组用缺省。
	osc, _ := obj["oscillation"].(map[string]any)
	// 摆动数值。
	for k, def := range padOscNums {
		// 记下读到的数。
		out["osc."+k] = padNum(osc, k, def)
	}
	// 摆动文本。
	for k, def := range padOscStrs {
		// 记下读到的文本。
		out["osc."+k] = padStr(osc, k, def)
	}
	return out
}

// applySeedWeld 用预置焊接参数字段表套一份工艺正文。
func applySeedWeld(t *testing.T, content []byte) []byte {
	// 这是辅助函数，报错行号算在调用方。
	t.Helper()
	// 取预置焊接参数这一份。
	seed, ok := SeedProcessTemplate(SeedTplWeld)
	// 取不到就停住。
	if !ok {
		// 预置模版不该缺。
		t.Fatal("seed weld template missing")
	}
	// 收成规范字段表。
	raw, err := Marshal(Schema{Root: RootObject, Fields: seed.Fields})
	// 字段表不合法就停住。
	if err != nil {
		// 报出原因。
		t.Fatal(err)
	}
	// 按工艺的套法套一遍。
	out, err := ApplyProcess(SeedTplWeld, raw, content)
	// 套不上就停住。
	if err != nil {
		// 报出原因。
		t.Fatal(err)
	}
	return out
}

// 示教器写得出来的正文（只写了一部分键、八种摆动、两种等待、倾角）套模版后，示教器读到的值不能变。
func TestSeedWeldKeepsPadSemantics(t *testing.T) {
	// 各种示教器会写、或老设备留下的正文。
	cases := []string{
		`{}`,
		`{"name":"只有名字"}`,
		`{"name":"倾角","leadAngle":3,"startLeadAngle":-2.5,"endLeadAngle":4}`,
		`{"name":"偏移文本","offsetX":"5","offsetY":"-1.5","offsetZ":"0"}`,
		`{"name":"没写摆动类型","oscillation":{"frequency":2,"amplitude":4}}`,
		`{"oscillation":{"type":"无摆动","waitTime":"包括","positionWait":"等待时间内位置继续移动"}}`,
		`{"oscillation":{"type":"三角波摆动","waitTime":"不包括","positionWait":"等待时间内位置静止"}}`,
		`{"oscillation":{"type":"直角L型三角波摆动"}}`,
		`{"oscillation":{"type":"圆形摆动-顺时针"}}`,
		`{"oscillation":{"type":"圆形摆动-逆时针"}}`,
		`{"oscillation":{"type":"正弦波摆动"}}`,
		`{"oscillation":{"type":"垂直L型正弦波摆动"}}`,
		`{"oscillation":{"type":"立焊三角摆动"}}`,
	}
	// 逐份核对。
	for _, body := range cases {
		// 套前和套后各解读一遍。
		before, after := padView(t, []byte(body)), padView(t, applySeedWeld(t, []byte(body)))
		// 逐个键比，报出是哪一个变了。
		for k, want := range before {
			// 套后读到的不一样就报。
			if !reflect.DeepEqual(after[k], want) {
				// 报出正文、键和前后的值。
				t.Errorf("%s: %s 套前 %v 套后 %v", body, k, want, after[k])
			}
		}
	}
}

// 老设备导出的工艺样例逐份套模版：示教器会读的字段套前套后全部相同。
func TestSeedWeldKeepsLegacySamples(t *testing.T) {
	// 样例在仓库 docs 下，相对本包往上五层。
	root := filepath.Join("..", "..", "..", "..", "..", "docs", "device-date", "processes")
	// 样例目录不在（只带 server 的构建环境）就跳过。
	if _, err := os.Stat(root); err != nil {
		// 说明为什么没跑。
		t.Skipf("legacy samples not found: %v", err)
	}
	// 比了多少份、多少份不一致。
	total, bad := 0, 0
	// 走遍样例目录。
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		// 走不动就交回。
		if err != nil {
			return err
		}
		// 只看 json 文件。
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".json") {
			return nil
		}
		// 读出原文。
		body, err := os.ReadFile(path)
		// 读不出就交回。
		if err != nil {
			return err
		}
		// 多比一份。
		total++
		// 套前和套后各解读一遍。
		before, after := padView(t, body), padView(t, applySeedWeld(t, body))
		// 有键不一样就记一份不一致。
		if !reflect.DeepEqual(before, after) {
			// 不一致数加一。
			bad++
			// 逐个键报出差别。
			for k, want := range before {
				// 只报变了的键。
				if !reflect.DeepEqual(after[k], want) {
					// 报出文件、键和前后的值。
					t.Errorf("%s: %s 套前 %v 套后 %v", path, k, want, after[k])
				}
			}
		}
		return nil
	})
	// 目录走不完就停住。
	if err != nil {
		// 报出原因。
		t.Fatal(err)
	}
	// 一份都没比到说明路径不对。
	if total == 0 {
		// 不能空跑当通过。
		t.Fatal("no legacy samples compared")
	}
	// 留下比对份数和不一致数。
	t.Logf("legacy samples compared=%d mismatched=%d", total, bad)
}
