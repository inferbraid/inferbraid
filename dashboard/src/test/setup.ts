import '@testing-library/jest-dom/vitest'
import { beforeEach } from 'vitest'

// jsdom does not implement the modal top layer.
HTMLDialogElement.prototype.showModal ??= function () { this.open = true }
HTMLDialogElement.prototype.close ??= function () { this.open = false }

beforeEach(() => {
  if (typeof window !== 'undefined' && window.location.hash) {
    window.history.replaceState(null, '', window.location.pathname + window.location.search)
  }
})
