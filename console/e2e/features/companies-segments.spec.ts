import type { Locator, Page } from '@playwright/test'
import { test, expect } from '../fixtures/auth'
import { mockCompanies, mockCompanySegments } from '../fixtures/companies'

// Company conditions in segments, in French, with the data of the companies design. SHOTS_DIR, when
// set, receives a screenshot of each screen the design shows, named after it, to compare the two.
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
// antd keeps the select lists it opened before in the page too: only the visible options count.
const openOption = (page: Page) => page.locator('.ant-select-dropdown .ant-select-item-option:visible')

const editDrawer = (page: Page) => page.getByRole('dialog', { name: 'Modifier le segment', exact: true })

// The last filter row of the open editor: its field, then its operator.
async function addFilter(page: Page, editor: Locator, search: string, field: string, operator: string) {
  await editor.getByRole('button', { name: "Filtrer sur un champ de l'entreprise" }).click()
  await editor.locator('.ant-select').filter({ hasText: 'Choisir un champ' }).last().click()
  await page.keyboard.type(search)
  await openOption(page).filter({ hasText: field }).first().click()
  await editor.locator('.ant-select').filter({ hasText: 'Opérateur' }).last().click()
  await openOption(page).filter({ hasText: new RegExp(`^${operator}$`) }).first().click()
}

const companyLeaf = {
  kind: 'leaf',
  leaf: {
    source: 'companies',
    company: {
      operator: 'in',
      scope: 'primary',
      filters: [
        { field_name: 'industry', field_type: 'string', operator: 'equals', string_values: ['Santé'] },
        { field_name: 'employee_count', field_type: 'number', operator: 'gte', number_values: [250] },
        { field_name: 'domain', field_type: 'string', operator: 'contains', string_values: ['.fr'] }
      ],
      role_operator: 'contains',
      role_value: 'achat'
    }
  }
}
const listLeaf = { kind: 'leaf', leaf: { source: 'contact_lists', contact_list: { operator: 'in', list_id: 'newsletter', status: 'active' } } }

test.describe('Company conditions in segments', () => {
  test('builds a company condition, saves the segment and lists its contacts with their company', async ({
    authenticatedPageWithData: page
  }) => {
    await page.addInitScript(() => {
      if (window === window.top) localStorage.setItem('contact_columns_visibility', JSON.stringify({ company: true }))
    })
    const companies = await mockCompanies(page)
    const segments = await mockCompanySegments(page, companies)
    await page.goto(`${W}/contacts?segment_id=sante-decideurs`)
    await expect(page.getByRole('heading', { name: 'Décideurs santé' })).toBeVisible()

    await page.getByRole('button', { name: 'Modifier le segment', exact: true }).click()
    const drawer = editDrawer(page)
    await expect(drawer).toBeVisible()

    await drawer.getByRole('button', { name: 'Condition', exact: true }).click()
    // The company entry sits between the list subscription and the activity.
    const entries = menu(page).getByRole('menuitem')
    await expect(entries.nth(1)).toContainText('Abonnement à la liste')
    await expect(entries.nth(2)).toContainText('Entreprise')
    await expect(entries.nth(3)).toContainText('Activité')
    await entries.filter({ hasText: 'Entreprise' }).click()

    const body = drawer.locator('.ant-drawer-body')
    await body.getByRole('combobox', { name: 'Quelles entreprises' }).click()
    await openOption(page).filter({ hasText: 'son entreprise principale' }).click()

    await addFilter(page, body, 'Secteur', 'Secteur', 'égal à')
    await body.getByPlaceholder('Saisissez une valeur').last().fill('Santé')
    await addFilter(page, body, 'Effectif', 'Effectif', 'supérieur ou égal à')
    await body.getByPlaceholder('Saisir un nombre').last().fill('250')
    await addFilter(page, body, 'Domaine', 'Domaine', 'contient')
    await body.locator('.ant-select').filter({ hasText: 'Appuyez sur Entrée pour ajouter une valeur' }).click()
    await page.keyboard.type('.fr')
    await page.keyboard.press('Enter')

    await body.getByRole('combobox', { name: 'Rôle', exact: true }).click()
    await openOption(page).filter({ hasText: /^contient$/ }).click()
    await body.getByRole('textbox', { name: 'Valeur du rôle' }).fill('achat')
    await expect(drawer.locator('[data-summary-tone]').filter({ hasText: 'Une condition est ouverte' })).toBeVisible()
    // The count follows the draft: let its refresh end before the capture.
    await expect(drawer.locator('.ant-spin-spinning')).toHaveCount(0)
    await shot(page, '09-segment-condition-entreprise')

    await body.getByRole('button', { name: 'Confirmer', exact: true }).click()
    // The saved sentence reads the condition back.
    await expect(body).toContainText('a pour entreprise principale')
    await expect(body).toContainText('supérieur ou égal à')
    await expect(body).toContainText('achat')
    await shot(page, '08-segment-conditions')

    await drawer.getByRole('button', { name: 'Condition', exact: true }).click()
    await expect(menu(page).getByRole('menuitem').filter({ hasText: 'Entreprise' })).toBeVisible()
    await shot(page, '10-segment-menu')
    await page.keyboard.press('Escape')
    await expect(menu(page)).toHaveCount(0)

    await drawer.getByRole('button', { name: 'Enregistrer', exact: true }).click()
    await expect(drawer).toBeHidden()
    expect(segments.writes).toEqual([
      {
        endpoint: 'segments.update',
        body: {
          workspace_id: 'test-workspace',
          id: 'sante-decideurs',
          name: 'Décideurs santé',
          color: 'blue',
          timezone: 'Europe/Paris',
          tree: { kind: 'branch', branch: { operator: 'and', leaves: [listLeaf, companyLeaf] } }
        }
      }
    ])

    // The segment view: what defines it, and its contacts with their main company.
    await expect(page.getByText('Défini par')).toBeVisible()
    const rows = page.locator('.ant-table-tbody .ant-table-row')
    await expect(rows).toHaveCount(3)
    await expect(rows.filter({ hasText: 'Claire Martin' })).toContainText('Clinique du Parc')
    await expect(rows.filter({ hasText: 'Thomas Petit' })).toContainText('Groupe hospitalier Rhône Santé')
    // The capture shows the page at rest: no save notice, no focus left on the edit button.
    await expect(page.locator('.ant-message-notice')).toHaveCount(0, { timeout: 10000 })
    await page.locator('body').click({ position: { x: 1000, y: 900 } })
    await shot(page, '07-segment-vue')
  })

  test('shows a segment of the contacts without a company, and creates one', async ({
    authenticatedPageWithData: page
  }) => {
    const companies = await mockCompanies(page)
    const segments = await mockCompanySegments(page, companies)
    await page.goto(`${W}/contacts?segment_id=sans-entreprise`)
    await expect(page.getByRole('heading', { name: 'Contacts sans entreprise' })).toBeVisible()

    await page.getByRole('button', { name: 'Modifier le segment', exact: true }).click()
    const drawer = editDrawer(page)
    await expect(drawer.locator('.ant-drawer-body')).toContainText("n'a aucune entreprise")
    await shot(page, '11-segment-sans-entreprise')
    await drawer.getByRole('button', { name: 'Annuler', exact: true }).first().click()
    await expect(drawer).toBeHidden()

    // A new segment with one condition: the contact has no company at all.
    await page.getByRole('button', { name: 'Nouveau segment', exact: true }).click()
    const create = page.getByRole('dialog', { name: 'Nouveau segment', exact: true })
    await create.getByRole('textbox', { name: 'Nom du segment' }).fill('Sans entreprise')
    await create.getByRole('button', { name: 'Condition', exact: true }).click()
    await menu(page).getByRole('menuitem').filter({ hasText: 'Entreprise' }).click()
    const body = create.locator('.ant-drawer-body')
    await body.locator('.ant-segmented-item').filter({ hasText: "n'a pas" }).click()
    await expect(body).toContainText('(aucune entreprise liée)')
    await body.getByRole('button', { name: 'Confirmer', exact: true }).click()
    await expect(body).toContainText("n'a aucune entreprise")
    await create.getByRole('button', { name: 'Créer', exact: true }).click()
    await expect(create).toBeHidden()

    expect(segments.writes).toHaveLength(1)
    expect(segments.writes[0].endpoint).toBe('segments.create')
    expect(segments.writes[0].body).toEqual({
      workspace_id: 'test-workspace',
      id: 'sans_entreprise',
      name: 'Sans entreprise',
      color: expect.any(String),
      timezone: 'Europe/Paris',
      tree: {
        kind: 'branch',
        branch: {
          operator: 'and',
          leaves: [
            { kind: 'leaf', leaf: { source: 'companies', company: { operator: 'not_in', scope: 'any', role_operator: 'any', filters: [] } } }
          ]
        }
      }
    })
  })
})
