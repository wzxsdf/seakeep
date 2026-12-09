// Package pricing 负责价格表与成本计算（设计 §8.3、§6.7）。
//
// 职责：加载用户可编辑的价格 JSON（模型 × 五类 token：input / output /
// cache_read / cache_write_5m / cache_write_1h），把 Usage 换算为成本；
// 价格缺失时明确报告「无法计价」，绝不猜一个数。
//
// 边界：二进制不内置任何厂商价格数据（LiteLLM 价格 JSON 的许可未核实前
// 不得随二进制分发——01 §16 待复核清单 7）；计算是纯函数，便于测试。
//
// 计划任务：T2.4。
package pricing
