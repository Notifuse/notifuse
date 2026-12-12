import type { Page } from '@playwright/test'
import { test, expect } from '../fixtures/auth'
import { CLAIRE, LEA, mockCompanies } from '../fixtures/companies'

// The screens are in French, with the data of the companies design. SHOTS_DIR, when set, receives
// a screenshot of each screen the design shows, named after it, to compare the two.
const W = '/console/workspace/test-workspace'
const SHOTS_DIR = process.env.SHOTS_DIR

test.use({ viewport: { width: 1600, height: 1000 } })

async function shot(page: Page, name: string) {
  if (!SHOTS_DIR) return
  // Let antd's motion (drawers, menus, tooltips) settle before the capture.
  await page.waitForTimeout(400)
  await page.screenshot({ path: `${SHOTS_DIR}/${name}.png` })
}

// antd keeps the menus it opened before in the page, hidden: only the open one counts.
const menu = (page: Page) => page.locator('.ant-dropdown:not(.ant-dropdown-hidden)')

const companiesTable = (page: Page) => page.locator('.ant-table-tbody').first()

test.describe('Companies', () => {
  test('lists the companies, opens one and links a contact to it', async ({ authenticatedPageWithData: page }) => {
    const store = await mockCompanies(page)
    await page.goto(`${W}/companies`)

    await expect(page.getByRole('heading', { name: 'Entreprises' })).toBeVisible()
    await expect(companiesTable(page).locator('.ant-table-row')).toHaveCount(9)
    const clinic = companiesTable(page).locator('.ant-table-row', { hasText: 'Clinique du Parc' })
    await expect(clinic).toContainText('cdp-lyon.fr')
    await expect(clinic).toContainText('Enterprise')
    await expect(clinic).toContainText('crm-10482')
    await shot(page, '01-entreprises-liste')

    await clinic.click()
    await expect(page).toHaveURL(/company=clinique-du-parc/)
    const sheet = page.getByRole('dialog').filter({ hasText: 'Lier des contacts' })
    await expect(sheet.getByText('Claire Martin')).toBeVisible()
    await expect(sheet.getByText('Emma Leroy')).toBeVisible()
    // Pauline's primary company is another one: its name stands in the "Primary company" column.
    await expect(sheet.locator('tr', { hasText: 'Pauline Morel' })).toContainText('Groupe hospitalier Rhône Santé')
    await expect(sheet.locator('tr', { hasText: 'Claire Martin' })).toContainText('Celle-ci')
    await shot(page, '02-fiche-entreprise')

    await sheet.getByRole('button', { name: 'Lier des contacts' }).click()
    const modal = page.getByRole('dialog', { name: 'Lier des contacts à Clinique du Parc' })
    await modal.getByLabel('E-mails des contacts').fill('julien.roux@mutuelle-armorique.fr')
    await modal.getByLabel('Rôle dans cette entreprise').fill('Consultant')
    await modal.getByRole('button', { name: 'Lier', exact: true }).click()
    await expect(modal).toBeHidden()

    expect(store.writes).toEqual([
      {
        endpoint: 'companies.link',
        body: {
          workspace_id: 'test-workspace',
          company_id: 'clinique-du-parc',
          contacts: [{ email: 'julien.roux@mutuelle-armorique.fr' }],
          role: 'Consultant'
        }
      }
    ])
    // The list is read again and holds the new contact, whose primary company stays his own.
    const julien = sheet.locator('tr', { hasText: 'Julien Roux' })
    await expect(julien).toContainText('Consultant')
    await expect(julien).toContainText('Mutuelle Armorique')
  })

  test('links a company from the contact sheet, makes it primary and removes the link', async ({
    authenticatedPageWithData: page
  }) => {
    const store = await mockCompanies(page)
    await page.goto(`${W}/contacts?contact=${encodeURIComponent(CLAIRE)}`)

    // The contact's three companies, each with its menu.
    for (const name of ['Clinique du Parc', 'Groupe hospitalier Rhône Santé', 'Mutuelle Armorique']) {
      await expect(page.getByRole('button', { name: `Actions pour ${name}` })).toBeVisible()
    }
    await expect(page.getByText('Directrice des achats · Clinique du Parc')).toBeVisible()
    await expect(page.getByText('Lié(e) à Mutuelle Armorique')).toBeVisible()
    await shot(page, '03-fiche-contact')

    // The menu of a company that is not the primary one.
    await page.getByRole('button', { name: 'Actions pour Groupe hospitalier Rhône Santé' }).click()
    await expect(menu(page).getByRole('menuitem', { name: 'Définir comme principale' })).toBeVisible()
    await expect(menu(page).getByRole('menuitem', { name: 'Retirer le lien' })).toBeVisible()
    await shot(page, '04-fiche-contact-menu')
    await page.keyboard.press('Escape')
    await expect(menu(page)).toHaveCount(0)

    await page.getByRole('button', { name: 'Lier à une entreprise' }).first().click()
    const modal = page.getByRole('dialog', { name: 'Lier à une entreprise' })
    await expect(modal.getByText('En faire son entreprise principale')).toBeVisible()
    await expect(modal).toContainText('Clinique du Parc')
    await shot(page, '05-lier-entreprise')

    await modal.getByRole('combobox').first().click()
    await page.keyboard.type('h')
    // antd keeps the role="option" nodes for screen readers only: the visible items are these.
    const item = (name: string) => page.locator('.ant-select-item-option', { hasText: name })
    const option = item('Hôtels Azur & Co')
    await expect(option).toBeVisible()
    // A company the contact is already linked to cannot be chosen again.
    await expect(item('Groupe hospitalier Rhône Santé')).toHaveClass(/ant-select-item-option-disabled/)
    await shot(page, '06-lier-entreprise-recherche')

    await option.click()
    await modal.getByLabel('Rôle dans cette entreprise').fill('Cliente')
    await modal.getByText('En faire son entreprise principale').click()
    await modal.getByRole('button', { name: 'Lier', exact: true }).click()
    await expect(modal).toBeHidden()
    expect(store.writes[0]).toEqual({
      endpoint: 'companies.link',
      body: {
        workspace_id: 'test-workspace',
        company_id: 'azur-hotels',
        contacts: [{ contact_id: '00000000-0000-4000-8000-000000000100' }],
        role: 'Cliente',
        set_primary: true
      }
    })
    await expect(page.getByText('Cliente · Hôtels Azur & Co')).toBeVisible()

    // Back to the clinic as the primary company.
    await page.getByRole('button', { name: 'Actions pour Clinique du Parc' }).click()
    await menu(page).getByRole('menuitem', { name: 'Définir comme principale' }).click()
    await expect(page.getByText('Directrice des achats · Clinique du Parc')).toBeVisible()
    expect(store.writes[1]).toEqual({
      endpoint: 'companies.setPrimary',
      body: { workspace_id: 'test-workspace', company_id: 'clinique-du-parc', contact_id: '00000000-0000-4000-8000-000000000100' }
    })

    // And the hotel link removed, after a confirmation, once the previous menu has closed.
    await expect(menu(page)).toHaveCount(0)
    await page.getByRole('button', { name: 'Actions pour Hôtels Azur & Co' }).click()
    await menu(page).getByRole('menuitem', { name: 'Retirer le lien' }).click()
    await page.getByRole('dialog', { name: /Retirer le lien à Hôtels Azur & Co/ }).getByRole('button', { name: 'Retirer' }).click()
    await expect(page.getByRole('button', { name: 'Actions pour Hôtels Azur & Co' })).toBeHidden()
    expect(store.writes[2]).toEqual({
      endpoint: 'companies.unlink',
      body: { workspace_id: 'test-workspace', company_id: 'azur-hotels', contacts: [{ contact_id: '00000000-0000-4000-8000-000000000100' }] }
    })
  })

  test('shows a contact without any company', async ({ authenticatedPageWithData: page }) => {
    await mockCompanies(page)
    await page.goto(`${W}/contacts?contact=${encodeURIComponent(LEA)}`)
    await expect(page.getByText("Ce contact n'est lié à aucune entreprise.")).toBeVisible()
    await shot(page, '13-fiche-contact-sans-entreprise')
  })

  test('shows the Company column once it is enabled', async ({ authenticatedPageWithData: page }) => {
    await mockCompanies(page)
    await page.addInitScript(() => {
      if (window === window.top) localStorage.setItem('contact_columns_visibility', JSON.stringify({ company: true }))
    })
    const listed = page.waitForRequest((request) => request.url().includes('/api/contacts.list') && request.url().includes('with_companies=true'))
    await page.goto(`${W}/contacts`)
    await listed

    await expect(page.getByRole('columnheader', { name: 'Entreprise', exact: true })).toBeVisible()
    const claire = page.locator('.ant-table-row', { hasText: CLAIRE })
    await expect(claire).toContainText('Clinique du Parc')
    await expect(claire).toContainText('+2')
    await shot(page, '12-contacts-colonne-entreprise')
  })
})
