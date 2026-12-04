import '@testing-library/jest-dom/vitest'

// jsdom does not implement the modal top layer.
HTMLDialogElement.prototype.showModal ??= function () { this.open = true }
HTMLDialogElement.prototype.close ??= function () { this.open = false }
