import type { Locale } from './index'

const en = {
  queryUnknown: 'Query support unknown. Check the Admin version.',
  unavailable: 'Query unavailable. Check the authorized data source.',
  unapplied: 'Configured but not applied. Check the original release with your administrator.',
  collectionUnknown: 'Collection state unknown. Ask your administrator to verify configuration.',
  exportOnly: 'Export only. Check your authorized external system.',
  contact: 'Contact your administrator to enable collection.',
  settings: 'Review the deployment settings for --enable-telemetry with the gateway administrator.',
  off: 'Built-in request telemetry is off. Request volume is unknown. ',
  unknownCoverage: 'Window coverage is unknown.',
  partial: 'Partial coverage. Check the reporting window.',
  delayed: 'Reporting delayed. Retry later.',
  expiredEvidence: 'Reporting evidence expired. Refresh the source.',
  unconfirmed: 'Application state unknown. Verify the original release.',
  dropped: (count: number) => `Dropped events: ${count}. Check collection capacity.`,
  through: (time: string) => `Reported through ${time}.`,
}

const zh = {
  queryUnknown: '查询能力未知，请检查管理端版本。',
  unavailable: '查询不可用，请检查已授权的数据源。',
  unapplied: '已配置但尚未应用，请与管理员核对原发布记录。',
  collectionUnknown: '采集状态未知，请联系管理员核对配置。',
  exportOnly: '仅导出。请到已授权的外部系统查看。',
  contact: '如需采集，请联系管理员开启。',
  settings: '请与网关管理员核对部署参数 --enable-telemetry。',
  off: '内置请求监控已关闭，请求量未知。',
  unknownCoverage: '时间范围覆盖情况未知。',
  partial: '数据覆盖不完整，请检查上报时间范围。',
  delayed: '上报延迟，请稍后重试。',
  expiredEvidence: '上报证据已过期，请刷新数据源。',
  unconfirmed: '应用状态未知，请核对原发布记录。',
  dropped: (count: number) => `已丢弃 ${count} 个事件，请检查采集容量。`,
  through: (time: string) => `上报截至 ${time}。`,
}

export const observationStatus = { en, 'zh-CN': zh } satisfies Record<Locale, typeof en>
