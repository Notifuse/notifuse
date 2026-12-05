import { useState } from 'react'
import { describe, it, expect, beforeEach } from 'vitest'
import { render, screen, fireEvent } from '@testing-library/react'
import { App, Form } from 'antd'
import { i18n } from '@lingui/core'
import { I18nProvider } from '@lingui/react'
import {
  completePermissions,
  createFullPermissions,
  type UserPermissions
} from '../../services/api/permissions'
import { finalApiKeyPrefix } from './apiKeyPrefix'
import { ApiKeyForm } from './ApiKeyForm'

i18n.loadAndActivate({ locale: 'en', messages: {} })

beforeEach(() => {
  window.API_ENDPOINT = 'https://api.example.com:8443/v1'
})

function Harness({ nameError }: { nameError?: string | null }) {
  const [name, setName] = useState('')
  const [permissions, setPermissions] = useState<UserPermissions>(() =>
    completePermissions(createFullPermissions())
  )
  return (
    <I18nProvider i18n={i18n}>
      <App>
        <Form layout="vertical" component="div">
          <ApiKeyForm
            name={name}
            onNameChange={setName}
            permissions={permissions}
            onPermissionsChange={setPermissions}
            nameError={nameError}
          />
          <output data-testid="final-prefix">{finalApiKeyPrefix(name)}</output>
        </Form>
      </App>
    </I18nProvider>
  )
}

describe('ApiKeyForm', () => {
  it('normalises the typed prefix, caps it at 64 chars, and shows the host without port', () => {
    render(<Harness />)

    const input = screen.getByLabelText('Key name')
    expect(input).toHaveAttribute('maxlength', '64')
    expect(screen.getByText('@api.example.com')).toBeInTheDocument()
    expect(document.body.textContent).not.toContain(':8443')

    fireEvent.change(input, { target: { value: 'My Key-Name!' } })
    expect(input).toHaveValue('my_key-name')
    expect(screen.getByTestId('final-prefix')).toHaveTextContent('my_key-name')
  })

  it('produces an empty final prefix when the name holds only underscores, hyphens and spaces', () => {
    render(<Harness />)

    const input = screen.getByLabelText('Key name')
    fireEvent.change(input, { target: { value: ' _ - _ ' } })
    expect(input).toHaveValue('___-___')
    expect(screen.getByTestId('final-prefix')).toHaveTextContent('')
  })

  it('shows a validation error under the key name field', () => {
    render(<Harness nameError="Please enter an API key name" />)

    const error = screen.getByText('Please enter an API key name')
    expect(error.closest('.ant-form-item')).toContainElement(screen.getByLabelText('Key name'))
  })
})
