package contenttpl

import "testing"

// 网页手填坐标的点关节是空数组：套模版后要原样留着，不能改回空，否则示教器圆弧会退成直线。
func TestHandFilledEmptyJointAnglesKept(t *testing.T) {
	// 手填点：有位姿，关节是空数组。
	pt := `{"id":"a","type":"END","pose":{"x":1.0,"y":2.0,"z":3.0,"rx":0.0,"ry":0.0,"rz":0.0},"jointAngles":[]}`
	// 三种焊道各放一个手填点。
	bodies := map[string]string{
		"single": `[{"kind":"single","templateId":"` + SeedTplSingle + `","points":[` + pt + `]}]`,
		"multi":  `[{"kind":"multi","templateId":"` + SeedTplMulti + `","basePath":{"id":"bp","points":[` + pt + `]}}]`,
		"tbar":   `[{"kind":"tbar","templateId":"` + SeedTplTBar + `","points":[` + pt + `]}]`,
	}
	// 逐种套一遍。
	for kind, body := range bodies {
		// 按空库三份套正文。
		got := applyOne(t, body)
		// 多层的点在基准层里，先换到基准层。
		if kind == "multi" {
			// 取出基准层。
			got = got["basePath"].(map[string]any)
		}
		// 取出那个手填点。
		p := got["points"].([]any)[0].(map[string]any)
		// 关节要还是数组。
		ja, ok := p["jointAngles"].([]any)
		// 变成空或补了值就中止。
		if !ok || len(ja) != 0 {
			// 带上原值停住。
			t.Fatalf("%s jointAngles %#v", kind, p["jointAngles"])
		}
		// 位姿也要留着。
		if p["pose"] == nil {
			// 带上原值停住。
			t.Fatalf("%s pose lost %v", kind, p)
		}
	}
}
