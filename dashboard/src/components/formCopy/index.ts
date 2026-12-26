import { useI18n } from '../../i18n'
import { shared } from './shared'
import { pools } from './pools'
import { resources } from './resources'
import { routing } from './routing'
import { governance } from './governance'

const messages = { ...shared, ...resources, ...pools, ...routing, ...governance }
type Message = keyof typeof messages

function createCopy(zh: boolean) {
  function copy(key: Message, ...values: (string | number)[]) {
    const template = zh ? messages[key] : key
    return template.replace(/\{(\d+)\}/g, (_, index) => String(values[Number(index)]))
  }
  // Only pass application-owned messages from helpers, never server data.
  function known(text?: string) {
    return zh && text && Object.hasOwn(messages, text) ? messages[text as Message] : text
  }
  return { copy, known, zh }
}

const localized = { en: createCopy(false), 'zh-CN': createCopy(true) }

export function useFormCopy() {
  return localized[useI18n().locale]
}
