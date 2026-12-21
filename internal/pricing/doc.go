// Package pricing 负责价格表与成本计算（设计 §8.3、§6.7；T2.4b 落地）。
//
// 职责：加载用户可编辑的价格 JSON（模型 × 五类 token：input / output / cache_read /
// cache_write_5m / cache_write_1h），把真实 usage 换算为金额。价格表格式：
//
//	{
//	  "currency": "CNY",            // ISO 4217 形状的三字母（大写归一；不查表、不换算）
//	  "unit": "per_million_tokens", // 唯一认可的单位
//	  "models": {
//	    "<模型名>": {"input": 1, "output": 2, "cache_read": 0.5, "cache_write_5m": 1.25, "cache_write_1h": 2}
//	  }
//	}
//
// （数字是假值。）校验从严：五类必填（不适用显式写 0）、单价非负、未知键拒绝、模型名
// 非空——缺项或拼错不能被静默当成免费；出错时指出哪个模型哪个字段，且不返回半份可用
// 的表。价格缺失（模型不在表里）时 Estimate 返回 ok=false，调用方如实报告「无法计价」，
// 绝不猜一个数。
//
// 边界：二进制不内置任何厂商价格数据（LiteLLM 价格 JSON 的许可未核实前不得随二进制
// 分发——01 §16 待复核清单 7）；本包只依赖标准库，不 import protocol / store；金额在
// 查询时由调用方算（库里只存 token，改价后重跑即重算）；不做币种换算、不做预算拦截
// （预算归 gateway/budget，届时复用本包）。
package pricing
