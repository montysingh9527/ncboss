# NCBOSS 支付接入与商户验收（开发中）

## 边界

真实商户授权、密钥、真实支付及退款由平台所有者在部署后提供和验证。开发分支默认不注册正式 GCash 网关，不开放未验收的通知入口，不发起真实付款。本文记录当前接口与后续接入验收要求，不代表正式环境已可用。

## PayMongo / GCash 当前接口

| 能力 | 当前开发接口 | 约束 |
| --- | --- | --- |
| 创建 | GatewayPayMongoCheckoutCreator.CreateReservedCheckout | 先提交唯一订单预留与锁价、绑定测试API凭据，再创建 Checkout；未知结果不可重发 |
| 查询 | GatewayPayMongoReceiptReader.RetrieveVerifiedReceipt | 认证GET，验证会话、引用、币种、金额、环境、到账及手续费 |
| 未知创建恢复 | GatewayPayMongoCandidateReader.RetrieveReservedPaidReceipt | 只使用已授权候选会话ID，不重新创建 |
| 关闭 | GatewayPayMongoCheckoutCloser.CloseReservedCheckout | 认证查询与关闭后再查询；已到账优先核验入账 |
| 通知接收 | PaymentService.AcceptPayMongoPaidEvent | 原始签名、渠道归属、创建凭据与接收绑定、唯一事件持久化；当前仅应用层，不是 HTTP URL |
| 消费与复核 | PaymentService.ConsumePayMongoPaidEvents / PayMongoEventQueue | 内部批处理已通过CI，认证查询、原子入账、有界重试；独立调度已提交待CI，默认未启用；矛盾关闭并发保护、异常人工复核与告警待接通 |

## 沙盒配置（占位示例，不含真实凭据）

```json
{
  "live": false,
  "sandbox_checkout": true,
  "sandbox_webhook": true,
  "secret_key": "<merchant-test-secret-key>",
  "webhook_secret": "<merchant-test-webhook-secret>",
  "php_exchange_rate": "<locked-quote-rate>",
  "success_url": "<approved-https-return-url>",
  "cancel_url": "<approved-https-return-url>"
}
```

渠道类型 official:gcash，交互模式 redirect。secret_key 和 webhook_secret 是不同用途的凭据；不要写入源码、聊天、日志或公开配置。PHP 汇率按报价锁定；其他币种的实际报价来源与有效期仍待接入。以上开关仅为内部沙盒能力，当前不等于生产注册成功。

## 后续真实接入的交付要求

- 管理后台支持授权商户配置、环境切换、密钥掩码/加密存储、最小权限、轮换和审计；未验收默认关闭。
- 独立安全 HTTPS 通知路由，按渠道确定商户归属；仅在验签和持久化成功后确认收到。具体 URL 在实际路由实现后公布，不能提前虚构。
- 自动查单以认证返回的收款事实为准，不以跳转成功或通知文本发货。
- 核对原币金额、顾客手续费、汇率、PHP整数分、渠道实际手续费、净收、退款及结算；保留不可变快照。
- 中文界面优先微信、支付宝、USDT；英文优先其余符合条件的支付渠道。排序不代表渠道已经具备收款能力。
- 其他渠道逐一确认商户权限、官方/授权接口、回调、查询、退款、支付金额与手续费差异，不能复用不匹配的凭据或伪造支付成功。

## 所有者实际联调验收

1. 使用独立测试环境与商户测试凭据，配置 HTTPS 地址、通知回调与测试订单；检查环境隔离。
2. 发起最小金额测试订单，验证付款、通知、认证查单、订单状态、唯一发货与实际费用；记录脱敏证据。
3. 测试重复通知、篡改签名、错误商户、金额不符、延迟通知、超时、关闭后到账、创建结果未知、密钥轮换与退款。未经核验不能发货。
4. 实测 PostgreSQL、Redis、任务重启、并发、备份与隔离恢复；核对账本和订单。
5. 正式环境由所有者批准开启；使用真实商户权限的小额交易核验到账、退款和结算。任何失败保持关闭并修复。

### 第35批关闭保护（待CI）
已接收并持久化的付款通知和尝试标记同一事务提交；关闭订单必须满足未收到付款线索的条件。线索不代表付款，迟到线索不能自动恢复已关闭订单。旧事件迁移、人工授权复核及真实数据库并发验证仍待完成。

### 第36批升级保护（待CI）
历史付款通知仅补齐本地关闭保护，不自动补造密钥绑定或确认付款。关闭路径在调用第三方前检查付款线索并再次读取尝试状态；远端与本地仍非原子事务，迟到资金须复核。升级需先停止旧worker和入口，备份并运行迁移后再验证恢复。
