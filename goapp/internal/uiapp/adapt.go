package uiapp

// adapt.go —— 绑定返回值 → present 要的 []map[string]any 的**唯一**兜底层。
//
// 为什么必须有这一层（两个 agent 各踩过一次，现象都很安静）：
// Go 口没有 JSON 往返。`PromoCurve()["points"]` 到界面手里是 **[]engine.PromoPoint**，
// `CycleSnapshot()["temp"]` 是 **[]*cycle.Row**（字段有 json tag，但类型不是 map）。
// 于是 `v.([]map[string]any)` 断言必然失败 → 曲线页一个点都没有、温度页逐日行永远是空，
// 界面还不报错，只是「什么都没画」。旧 Wails 口靠 JSON 序列化把这层差异吃掉了，换 UI 就露出来。
//
// 规矩：**绑定返回值一律走 anyMaps，不许直接断言具体切片类型**。
// （图表那条路已有 chart_paint.go::rowsOf/parseMinuteSeries，它要的是按下标取值，不产出 map；
// 这里产出 map 是因为 present 的文案/表格口径签名就是 []map[string]any。）

import (
	"encoding/json"
	"reflect"
	"strings"
)

// anyMaps 把「一段行」统一成 []map[string]any。认这几种形状：
//
//	[]map[string]any        快路径，原样返回（不复制）
//	[]any / 任意切片、数组    逐元素转换（元素可以是 map、结构体、结构体指针）
//	nil                     nil
//
// 认不出来的（map 的键不是 string、字段全是非导出的）就跳过那一行，不猜。
func anyMaps(v any) []map[string]any {
	switch x := v.(type) {
	case nil:
		return nil
	case []map[string]any:
		return x
	}
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Ptr {
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return nil
	}
	out := make([]map[string]any, 0, rv.Len())
	for i := 0; i < rv.Len(); i++ {
		if m := anyMap(rv.Index(i).Interface()); m != nil {
			out = append(out, m)
		}
	}
	return out
}

// anyMap 一行：map（键为字符串的任意 map）或结构体/结构体指针 → map[string]any。
// 结构体的键名优先 json tag（引擎那批类型都带 tag，与 Wails 口 JSON 出来的键一致），
// 没 tag 就用小写字段名，另外把 **原字段名**也塞进去（present 里少数字段按 Go 侧名字取）。
func anyMap(row any) map[string]any {
	switch m := row.(type) {
	case map[string]any:
		return m
	}
	// **先看 MarshalJSON**：`cycle.Row` 这类"逻辑字段装在一个 map 里"的行类型，按反射展开
	// 只会得到 {"F":{…},"f":{…}} 两个键（`strings.ToLower(字段名)` 那条塞的），
	// 列名一个都对不上 ⇒ 相位表照样有 269 行、照样调 646 次 cell 回调，**但每一格都是空的**，
	// 界面上就是「周期相位这一页什么都没有」（2026-12-01 现场，温度/辨识度同一套转换，一起中招）。
	// 走它自己的 JSON：键名与 Wails/浏览器看到的完全同一份，不在这里另立一套口径。
	if jm, ok := row.(json.Marshaler); ok {
		if b, err := json.Marshal(jm); err == nil {
			var m map[string]any
			if json.Unmarshal(b, &m) == nil {
				return m
			}
		}
	}
	rv := reflect.ValueOf(row)
	for rv.Kind() == reflect.Ptr || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}
	switch rv.Kind() {
	case reflect.Map:
		if rv.Type().Key().Kind() != reflect.String {
			return nil
		}
		out := make(map[string]any, rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			out[iter.Key().String()] = adaptValue(iter.Value().Interface())
		}
		return out
	case reflect.Struct:
		t := rv.Type()
		out := make(map[string]any, t.NumField())
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if f.PkgPath != "" {
				continue // 非导出字段读不到
			}
			v := adaptValue(rv.Field(i).Interface())
			if tag := strings.Split(f.Tag.Get("json"), ",")[0]; tag != "" && tag != "-" {
				out[tag] = v
			} else {
				out[strings.ToLower(f.Name)] = v
			}
			out[f.Name] = v
		}
		return out
	}
	return nil
}

// adaptValue 递归：把**容器形状**也改成 JSON 看到的樣子（切片→`[]any`、map→`map[string]any`、
// 指针→指的东西、nil 指针→真的 nil）。
//
// 为什么必须递归（2026-12-01 第二次现场）：`present.IdentCards` 那句
// `e["leader2"].([]any)` 是按浏览器看到的样子写的，而适配器只降了**顶层**类型，
// 叶子留下 `[]map[string]any` ⇒ 断言失败 → 列表当空 ⇒ 辨识度页「8 张卡片、每组无候选」，
// 页面看着就是没数据，而日志里卡片数还是 8（`adapt_test.go` 当时还把错形状钉住了）。
// 现在：容器一律归一，**结构体值**（比如 time.Time 这种直接给 Str 打印的）不动，
// 免得把"一句话读数"变成一张表。
func adaptValue(v any) any {
	if v == nil {
		return nil
	}
	if _, ok := v.([]byte); ok {
		return v // JSON 口径是 base64 字符串，这里别把它拆成一堆数字
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Ptr, reflect.Interface:
		if rv.IsNil() {
			return nil // 必须是真 nil：`any((*float64)(nil)) != nil`，present 那些 nil 判断会被类型化 nil 骗过
		}
		return adaptValue(rv.Elem().Interface())
	case reflect.Slice, reflect.Array:
		if rv.Kind() == reflect.Slice && rv.IsNil() {
			return nil // JSON 给 null；留个 `[]T(nil)` 会让上层 len 检查伪装成「有但空」
		}
		out := make([]any, rv.Len())
		for i := range out {
			out[i] = adaptElem(rv.Index(i).Interface())
		}
		return out
	case reflect.Map:
		if rv.Type().Key().Kind() != reflect.String {
			return v
		}
		out := make(map[string]any, rv.Len())
		it := rv.MapRange()
		for it.Next() {
			out[it.Key().String()] = adaptValue(it.Value().Interface())
		}
		return out
	}
	return v
}

// adaptElem 列表里的一个元素：是"行"（map / 结构体 / 结构体指针 / json.Marshaler）就变 map，
// 否则按容器递归（标量原样）。
func adaptElem(v any) any {
	if m := anyMap(v); m != nil {
		return m
	}
	return adaptValue(v)
}

// identityMaps 周期快照里的 identity：Go 侧是
//
//	map[string]map[string][]*cycle.Identity   （概念 → 组 → 候选）
//
// 而 present.IdentCards 的签名是 JSON 时代定下来的 `map[string]any` + 叶子 `[]any`
// （Wails 口经 JSON 就是这个形状）。这里整份递归归一（`adaptValue`），**语义不动、只把容器形状对齐**；
// 认不出来就返回 nil（界面上辨识度页会写「没拿到」，不会拿半个结构去猜）。
func identityMaps(v any) map[string]any {
	if m, ok := adaptValue(v).(map[string]any); ok {
		return m
	}
	return nil
}

// mapVal 按候选键名取第一个取到的值（绑定里同一个意思可能有 t/time 两种写法时用）。
func mapVal(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			return v
		}
	}
	return nil
}
