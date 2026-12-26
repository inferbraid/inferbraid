import { denied, expired, unknownSupport, unsupported, unsupportedFilter } from '../lib/capabilities'
import type { Locale } from './index'

const translations = new Map([
  [denied, '没有此范围的访问权限。请选择已授权的命名空间和发布组，或联系管理员申请权限。'],
  [expired, '权限信息已过期，请刷新权限后继续。'],
  [unknownSupport, '支持情况未知，请核对管理端版本和接口地址。'],
  [unsupported, '当前版本不支持此功能，请核对管理端版本。'],
  [unsupportedFilter, '此筛选条件不可用，请调整查询范围或检查管理端版本。'],
  ['Query unavailable. Retry or contact your administrator.', '查询不可用，请重试或联系管理员。'],
  ['Query failed. Check the connection and retry.', '查询失败，请检查网络连接后重试。'],
])

export function issueText(issue: string, locale: Locale) {
  return locale === 'zh-CN' ? translations.get(issue) ?? issue : issue
}
