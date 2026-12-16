# 架构决策目录

> 上级目录：[工程文档](../index.md)

## 范围

本分类记录跨模块设计所解决的问题、考虑过的方案和接受的代价。现行契约见[架构](../architecture/index.md)与[接口](../interfaces/index.md)，版本切换与回退见[升级说明](../operations/upgrade_notes.md)。

## 文档

- [协议转换为何采用单一 IR](protocol_conversion_ir_refactor.md)：有序消息、流事件、推理重放与原生转发的方案取舍，以及一次切换时的差异裁决和验收证据。读取时机：评估新的转换路径、改变跨轮状态归属或追溯 D1 至 D14 时读取。
