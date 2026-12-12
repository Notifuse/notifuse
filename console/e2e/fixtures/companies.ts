// Companies in French, served over the default API mocks of authenticatedPageWithData. The data
// is the one of the companies design, and the links change as the tests link, unlink or choose a
// primary company, as the real API would.
import type { Page, Route } from '@playwright/test'
import { mockUserMeResponse, mockWorkspace } from './mock-data'

const json = (data: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(data) })
const notFound = (error: string) => json({ error }, 404)

interface Seed {
  id: string
  name: string
  domains: string[]
  industry: string
  employee_count: number
  city: string
  country: string
  external_id?: string
  plan?: string
  manager?: string
  created_at: string
  contacts: number
  primaries: number
}

const SEEDS: Seed[] = [
  { id: 'clinique-du-parc', name: 'Clinique du Parc', domains: ['clinique-du-parc.fr', 'cdp-lyon.fr'], industry: 'Santé', employee_count: 320, city: 'Lyon', country: 'FR', external_id: 'crm-10482', plan: 'Enterprise', manager: 'Hugo (commercial)', created_at: '2026-03-12T09:14:00Z', contacts: 38, primaries: 31 },
  { id: 'rhone-sante', name: 'Groupe hospitalier Rhône Santé', domains: ['rhone-sante.fr'], industry: 'Santé', employee_count: 1850, city: 'Villeurbanne', country: 'FR', external_id: 'crm-10377', plan: 'Custom', created_at: '2026-02-03T15:40:00Z', contacts: 112, primaries: 97 },
  { id: 'mutuelle-armorique', name: 'Mutuelle Armorique', domains: ['mutuelle-armorique.fr'], industry: 'Assurance', employee_count: 640, city: 'Rennes', country: 'FR', external_id: 'crm-10511', plan: 'Enterprise', created_at: '2026-04-22T08:02:00Z', contacts: 24, primaries: 20 },
  { id: 'marceau', name: 'Boulangeries Marceau', domains: ['marceau.fr'], industry: 'Commerce de détail', employee_count: 120, city: 'Bordeaux', country: 'FR', plan: 'Agency', created_at: '2026-05-06T10:21:00Z', contacts: 9, primaries: 8 },
  { id: 'val-dore', name: 'Communauté de communes du Val Doré', domains: ['cc-valdore.fr'], industry: 'Secteur public', employee_count: 85, city: 'Beaune', country: 'FR', created_at: '2026-06-18T13:55:00Z', contacts: 6, primaries: 6 },
  { id: 'banque-lumen', name: 'Banque Lumen', domains: ['banque-lumen.fr', 'lumen.bank'], industry: 'Finance', employee_count: 2400, city: 'Paris', country: 'FR', external_id: 'crm-10620', plan: 'Enterprise', created_at: '2026-07-01T07:30:00Z', contacts: 51, primaries: 49 },
  { id: 'pixel-nord', name: 'Studio Pixel Nord', domains: ['pixelnord.fr'], industry: 'Agence', employee_count: 18, city: 'Lille', country: 'FR', plan: 'Agency', created_at: '2026-08-09T16:12:00Z', contacts: 4, primaries: 4 },
  { id: 'azur-hotels', name: 'Hôtels Azur & Co', domains: ['azur-hotels.com'], industry: 'Hôtellerie', employee_count: 290, city: 'Nice', country: 'FR', created_at: '2026-09-27T11:45:00Z', contacts: 17, primaries: 15 },
  { id: 'alpen-klinik', name: 'Alpenklinik Bern', domains: ['alpenklinik.ch'], industry: 'Santé', employee_count: 300, city: 'Berne', country: 'CH', created_at: '2026-10-14T09:05:00Z', contacts: 0, primaries: 0 }
]

interface Person {
  email: string
  first_name: string
  last_name: string
  job_title?: string
  city: string
  created_at: string
  lists: { list_id: string; status: string; created_at: string }[]
}

const PEOPLE: Person[] = [
  { email: 'claire.martin@clinique-du-parc.fr', first_name: 'Claire', last_name: 'Martin', job_title: 'Directrice des achats', city: 'Lyon', created_at: '2026-03-12T09:20:00Z', lists: [{ list_id: 'newsletter', status: 'active', created_at: '2026-03-12T09:20:00Z' }, { list_id: 'produit', status: 'active', created_at: '2026-04-02T08:00:00Z' }] },
  { email: 'julien.roux@mutuelle-armorique.fr', first_name: 'Julien', last_name: 'Roux', job_title: 'DSI', city: 'Rennes', created_at: '2026-04-22T08:10:00Z', lists: [{ list_id: 'newsletter', status: 'active', created_at: '2026-04-22T08:10:00Z' }] },
  { email: 'sophie.bernard@marceau.fr', first_name: 'Sophie', last_name: 'Bernard', job_title: 'Responsable marketing', city: 'Bordeaux', created_at: '2026-05-06T10:30:00Z', lists: [{ list_id: 'newsletter', status: 'active', created_at: '2026-05-06T10:30:00Z' }, { list_id: 'webinaires', status: 'unsubscribed', created_at: '2026-06-01T10:30:00Z' }] },
  { email: 'thomas.petit@rhone-sante.fr', first_name: 'Thomas', last_name: 'Petit', job_title: 'Responsable communication', city: 'Villeurbanne', created_at: '2026-02-03T15:45:00Z', lists: [{ list_id: 'newsletter', status: 'active', created_at: '2026-02-03T15:45:00Z' }] },
  { email: 'amina.diallo@pixelnord.fr', first_name: 'Amina', last_name: 'Diallo', job_title: 'Cheffe de projet', city: 'Lille', created_at: '2026-08-09T16:20:00Z', lists: [{ list_id: 'produit', status: 'active', created_at: '2026-08-09T16:20:00Z' }] },
  { email: 'nicolas.garnier@banque-lumen.fr', first_name: 'Nicolas', last_name: 'Garnier', job_title: 'Responsable conformité', city: 'Paris', created_at: '2026-07-01T07:40:00Z', lists: [{ list_id: 'newsletter', status: 'pending', created_at: '2026-07-01T07:40:00Z' }] },
  { email: 'emma.leroy@clinique-du-parc.fr', first_name: 'Emma', last_name: 'Leroy', job_title: 'Cadre de santé', city: 'Lyon', created_at: '2026-03-20T12:00:00Z', lists: [{ list_id: 'newsletter', status: 'active', created_at: '2026-03-20T12:00:00Z' }] },
  { email: 'marc.fontaine@cc-valdore.fr', first_name: 'Marc', last_name: 'Fontaine', job_title: 'Chargé de communication', city: 'Beaune', created_at: '2026-06-18T14:00:00Z', lists: [{ list_id: 'newsletter', status: 'active', created_at: '2026-06-18T14:00:00Z' }] },
  { email: 'lea.dubois@gmail.com', first_name: 'Léa', last_name: 'Dubois', city: 'Nantes', created_at: '2026-09-02T18:30:00Z', lists: [{ list_id: 'newsletter', status: 'active', created_at: '2026-09-02T18:30:00Z' }] },
  { email: 'karim.haddad@azur-hotels.com', first_name: 'Karim', last_name: 'Haddad', job_title: 'Directeur commercial', city: 'Nice', created_at: '2026-09-27T11:50:00Z', lists: [{ list_id: 'webinaires', status: 'active', created_at: '2026-09-27T11:50:00Z' }] },
  { email: 'pauline.morel@rhone-sante.fr', first_name: 'Pauline', last_name: 'Morel', job_title: 'Acheteuse', city: 'Villeurbanne', created_at: '2026-02-10T10:00:00Z', lists: [{ list_id: 'newsletter', status: 'active', created_at: '2026-02-10T10:00:00Z' }] }
]

interface Link {
  email: string
  company_id: string
  role?: string
  explicit: boolean
  created_at: string
}

const LINKS: Link[] = [
  { email: 'claire.martin@clinique-du-parc.fr', company_id: 'clinique-du-parc', role: 'Directrice des achats', explicit: true, created_at: '2026-03-12T09:20:00Z' },
  { email: 'claire.martin@clinique-du-parc.fr', company_id: 'rhone-sante', role: 'Référente achats du groupe', explicit: false, created_at: '2026-05-14T10:00:00Z' },
  { email: 'claire.martin@clinique-du-parc.fr', company_id: 'mutuelle-armorique', role: 'Administratrice', explicit: false, created_at: '2026-09-30T08:00:00Z' },
  { email: 'emma.leroy@clinique-du-parc.fr', company_id: 'clinique-du-parc', role: 'Cadre de santé', explicit: false, created_at: '2026-03-20T12:00:00Z' },
  { email: 'julien.roux@mutuelle-armorique.fr', company_id: 'mutuelle-armorique', role: 'DSI', explicit: true, created_at: '2026-04-22T08:10:00Z' },
  { email: 'sophie.bernard@marceau.fr', company_id: 'marceau', role: 'Responsable marketing', explicit: true, created_at: '2026-05-06T10:30:00Z' },
  { email: 'amina.diallo@pixelnord.fr', company_id: 'pixel-nord', role: 'Cheffe de projet', explicit: true, created_at: '2026-08-09T16:20:00Z' },
  { email: 'amina.diallo@pixelnord.fr', company_id: 'marceau', role: 'Agence partenaire', explicit: false, created_at: '2026-08-12T09:00:00Z' },
  { email: 'thomas.petit@rhone-sante.fr', company_id: 'rhone-sante', role: 'Responsable communication', explicit: true, created_at: '2026-02-03T15:45:00Z' },
  { email: 'pauline.morel@rhone-sante.fr', company_id: 'rhone-sante', role: 'Acheteuse', explicit: true, created_at: '2026-02-10T10:00:00Z' },
  { email: 'pauline.morel@rhone-sante.fr', company_id: 'clinique-du-parc', role: 'Acheteuse (mise à disposition)', explicit: false, created_at: '2026-06-02T10:00:00Z' },
  { email: 'nicolas.garnier@banque-lumen.fr', company_id: 'banque-lumen', role: 'Responsable conformité', explicit: true, created_at: '2026-07-01T07:40:00Z' },
  { email: 'marc.fontaine@cc-valdore.fr', company_id: 'val-dore', role: 'Chargé de communication', explicit: true, created_at: '2026-06-18T14:00:00Z' },
  { email: 'karim.haddad@azur-hotels.com', company_id: 'azur-hotels', role: 'Directeur commercial', explicit: true, created_at: '2026-09-27T11:50:00Z' }
]

const LISTS = [
  { id: 'newsletter', name: 'Newsletter mensuelle' },
  { id: 'produit', name: 'Nouveautés produit' },
  { id: 'webinaires', name: 'Webinaires' }
].map((l) => ({ ...l, description: '', is_double_optin: true, is_public: true, created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z' }))

export const FR_WORKSPACE = {
  ...mockWorkspace,
  name: 'Atelier Nova',
  settings: {
    ...mockWorkspace.settings,
    timezone: 'Europe/Paris',
    custom_fields: {},
    company_custom_field_labels: { custom_string_1: 'Plan', custom_string_2: 'Compte géré par' }
  }
}

const contactId = (index: number) => `00000000-0000-4000-8000-${String(index + 100).padStart(12, '0')}`
export const CLAIRE = 'claire.martin@clinique-du-parc.fr'
export const LEA = 'lea.dubois@gmail.com'

/** The links of one page: tests change them through the mocked endpoints. */
export interface CompaniesStore {
  links: Link[]
  /** The bodies of the company writes, in order. */
  writes: { endpoint: string; body: Record<string, unknown> }[]
}

function effectiveLinks(store: CompaniesStore, email: string) {
  const links = store.links.filter((l) => l.email === email).sort((a, b) => a.created_at.localeCompare(b.created_at))
  const primary = links.find((l) => l.explicit) ?? links[0]
  return [...links].sort((a, b) => Number(b === primary) - Number(a === primary)).map((l) => ({ link: l, primary: l === primary }))
}

function contactOf(store: CompaniesStore, person: Person) {
  const index = PEOPLE.indexOf(person)
  const companies = effectiveLinks(store, person.email).map(({ link, primary }) => {
    const company = SEEDS.find((s) => s.id === link.company_id)!
    return {
      company_id: company.id,
      ...(company.external_id ? { external_id: company.external_id } : {}),
      name: company.name,
      domain: company.domains[0],
      ...(link.role ? { role: link.role } : {}),
      is_primary: primary,
      primary_explicit: primary && link.explicit,
      source: 'api',
      created_at: link.created_at
    }
  })
  return {
    id: contactId(index),
    email: person.email,
    first_name: person.first_name,
    last_name: person.last_name,
    ...(person.job_title ? { job_title: person.job_title } : {}),
    country: 'FR',
    city: person.city,
    language: 'fr',
    timezone: 'Europe/Paris',
    created_at: person.created_at,
    updated_at: '2026-11-30T10:00:00Z',
    contact_lists: person.lists.map((l) => ({ email: person.email, ...l, updated_at: l.created_at })),
    contact_segments: [],
    companies
  }
}

function companyOf(store: CompaniesStore, seed: Seed, withStats: boolean) {
  const links = store.links.filter((l) => l.company_id === seed.id)
  const last = links.map((l) => l.created_at).sort().pop()
  return {
    id: seed.id,
    name: seed.name,
    ...(seed.external_id ? { external_id: seed.external_id } : {}),
    industry: seed.industry,
    employee_count: seed.employee_count,
    city: seed.city,
    country: seed.country,
    ...(seed.plan ? { custom_string_1: seed.plan } : {}),
    ...(seed.manager ? { custom_string_2: seed.manager } : {}),
    domains: seed.domains,
    primary_domain: seed.domains[0],
    created_at: seed.created_at,
    updated_at: '2026-11-28T13:02:00Z',
    ...(withStats
      ? { stats: { contact_count: Math.max(seed.contacts, links.length), primary_contact_count: seed.primaries, ...(last ? { last_linked_at: last } : {}) } }
      : {})
  }
}

const claireTimeline = [
  { id: 't1', entity_type: 'contact_company', kind: 'company.linked', created_at: '2026-09-30T08:00:00Z', entity_id: 'mutuelle-armorique', changes: { company_id: { new: 'mutuelle-armorique' }, company_name: { new: 'Mutuelle Armorique' }, role: { new: 'Administratrice' }, is_primary: { new: false } } },
  { id: 't2', entity_type: 'contact_company', kind: 'company.linked', created_at: '2026-05-14T10:00:00Z', entity_id: 'rhone-sante', changes: { company_id: { new: 'rhone-sante' }, company_name: { new: 'Groupe hospitalier Rhône Santé' }, role: { new: 'Référente achats du groupe' }, is_primary: { new: false } } },
  { id: 't3', entity_type: 'contact_list', kind: 'list.subscribed', created_at: '2026-04-02T08:00:00Z', entity_id: 'produit', changes: { list_id: { new: 'produit' }, status: { new: 'active' } } },
  { id: 't4', entity_type: 'contact_company', kind: 'company.link_updated', created_at: '2026-03-12T09:21:00Z', entity_id: 'clinique-du-parc', changes: { company_name: { new: 'Clinique du Parc' }, is_primary: { old: false, new: true } } },
  { id: 't5', entity_type: 'contact_company', kind: 'company.linked', created_at: '2026-03-12T09:20:30Z', entity_id: 'clinique-du-parc', changes: { company_id: { new: 'clinique-du-parc' }, company_name: { new: 'Clinique du Parc' }, role: { new: 'Directrice des achats' }, is_primary: { new: false } } },
  { id: 't6', entity_type: 'contact_list', kind: 'list.subscribed', created_at: '2026-03-12T09:20:10Z', entity_id: 'newsletter', changes: { list_id: { new: 'newsletter' }, status: { new: 'active' } } },
  { id: 't7', entity_type: 'contact', kind: 'contact.created', created_at: '2026-03-12T09:20:00Z', changes: {} }
].map((e) => {
  const company = SEEDS.find((s) => s.id === e.entity_id)
  const list = LISTS.find((l) => l.id === e.entity_id)
  return {
    ...e,
    email: CLAIRE,
    contact_id: contactId(0),
    operation: e.kind === 'contact.created' ? 'insert' : 'update',
    db_created_at: e.created_at,
    entity_data: company ? { id: company.id, name: company.name } : list ? { name: list.name } : undefined
  }
})

function linkResult(email: string, status: string) {
  const person = PEOPLE.find((p) => p.email === email)
  return { ...(person ? { contact_id: contactId(PEOPLE.indexOf(person)) } : {}), email, status }
}

function emailOf(contact: { contact_id?: string; email?: string }) {
  if (contact.email) return contact.email
  return PEOPLE.find((_, i) => contactId(i) === contact.contact_id)?.email
}

/**
 * Serves the companies, their contacts and the French workspace over the default mocks. Call it
 * after the page fixture is set up: routes added later answer first.
 */
export async function mockCompanies(page: Page): Promise<CompaniesStore> {
  const store: CompaniesStore = { links: LINKS.map((l) => ({ ...l })), writes: [] }
  await page.addInitScript(() => {
    if (window === window.top) localStorage.setItem('locale', 'fr')
  })
  await page.route('https://localapi.notifuse.com:4000/**', async (route: Route) => {
    const request = route.request()
    if (request.resourceType() !== 'fetch' && request.resourceType() !== 'xhr') return route.fallback()
    const url = new URL(request.url())
    const path = url.pathname
    const params = url.searchParams
    const body = (request.postDataJSON() ?? {}) as Record<string, unknown>

    if (path.endsWith('/api/user.me')) return route.fulfill(json({ ...mockUserMeResponse, user: { ...mockUserMeResponse.user, timezone: 'Europe/Paris' }, workspaces: [FR_WORKSPACE] }))
    if (path.endsWith('/api/workspaces.get')) return route.fulfill(json({ workspace: FR_WORKSPACE }))
    if (path.endsWith('/api/lists.list')) return route.fulfill(json({ lists: LISTS }))
    if (path.endsWith('/api/segments.list')) return route.fulfill(json({ segments: [] }))

    if (path.endsWith('/api/contacts.list')) {
      const companyId = params.get('company_id')
      const search = (params.get('email') ?? params.get('search') ?? '').toLowerCase()
      let people = PEOPLE
      if (companyId) people = people.filter((p) => store.links.some((l) => l.email === p.email && l.company_id === companyId))
      if (search) people = people.filter((p) => `${p.first_name} ${p.last_name} ${p.email}`.toLowerCase().includes(search))
      const contacts = people.map((p) => contactOf(store, p))
      // A company's sheet shows a few of its contacts: the others are counted, on a next page.
      const seed = SEEDS.find((s) => s.id === companyId)
      const total = seed && !search && !params.get('cursor') ? Math.max(seed.contacts, contacts.length) : contacts.length
      return route.fulfill(json({ contacts, total, next_cursor: total > contacts.length ? 'next' : null }))
    }
    if (path.endsWith('/api/contacts.count') || path.endsWith('/api/contacts.total')) return route.fulfill(json({ total_contacts: 2481 }))
    if (path.endsWith('/api/contacts.getByEmail') || path.endsWith('/api/contacts.getByID')) {
      const person = PEOPLE.find((p, i) => p.email === params.get('email') || contactId(i) === params.get('id'))
      return person ? route.fulfill(json({ contact: contactOf(store, person) })) : route.fulfill(notFound('contact not found'))
    }
    if (path.endsWith('/api/timeline.list')) {
      const email = params.get('email') ?? ''
      const id = params.get('contact_id') ?? ''
      const forClaire = email === CLAIRE || id === contactId(0)
      return route.fulfill(json({ timeline: forClaire ? claireTimeline : [], next_cursor: null }))
    }

    if (path.endsWith('/api/companies.list')) {
      const search = (params.get('search') ?? '').toLowerCase()
      const rows = SEEDS.filter((s) => !search || [s.name, s.external_id ?? '', ...s.domains].some((v) => v.toLowerCase().includes(search)))
      const withStats = params.get('with_stats') === 'true'
      return route.fulfill(json({ companies: rows.map((s) => companyOf(store, s, withStats)), ...(params.get('with_total') === 'true' ? { total: rows.length } : {}) }))
    }
    if (path.endsWith('/api/companies.get')) {
      const seed = SEEDS.find((s) => s.id === params.get('id'))
      return seed ? route.fulfill(json({ company: companyOf(store, seed, true) })) : route.fulfill(notFound('company not found'))
    }
    if (path.endsWith('/api/companies.link')) {
      store.writes.push({ endpoint: 'companies.link', body })
      const companyId = String(body.company_id)
      const results = (body.contacts as { contact_id?: string; email?: string }[]).map((c) => {
        const email = emailOf(c)
        if (!email || !PEOPLE.some((p) => p.email === email)) return { email: c.email, status: 'contact_not_found' }
        let link = store.links.find((l) => l.email === email && l.company_id === companyId)
        const status = link ? 'updated' : 'linked'
        if (!link) {
          link = { email, company_id: companyId, explicit: false, created_at: new Date().toISOString() }
          store.links.push(link)
        }
        if ('role' in body) link.role = (body.role as string | null) ?? undefined
        if (body.set_primary === true) {
          for (const l of store.links) if (l.email === email) l.explicit = false
          link.explicit = true
        }
        return linkResult(email, status)
      })
      return route.fulfill(json({ results }))
    }
    if (path.endsWith('/api/companies.unlink')) {
      store.writes.push({ endpoint: 'companies.unlink', body })
      const companyId = String(body.company_id)
      const results = (body.contacts as { contact_id?: string; email?: string }[]).map((c) => {
        const email = emailOf(c) ?? ''
        const before = store.links.length
        store.links = store.links.filter((l) => !(l.email === email && l.company_id === companyId))
        return linkResult(email, store.links.length < before ? 'unlinked' : 'not_linked')
      })
      return route.fulfill(json({ results }))
    }
    if (path.endsWith('/api/companies.setPrimary')) {
      store.writes.push({ endpoint: 'companies.setPrimary', body })
      const email = emailOf({ contact_id: String(body.contact_id) }) ?? ''
      const link = store.links.find((l) => l.email === email && l.company_id === body.company_id)
      if (!link) return route.fulfill(notFound('contact is not linked to this company'))
      for (const l of store.links) if (l.email === email) l.explicit = false
      link.explicit = true
      return route.fulfill(json(linkResult(email, 'updated')))
    }
    return route.fallback()
  })
  return store
}

// The segments of the companies design. « Décideurs santé » starts with its list condition alone:
// the tests build its company condition, and the update replaces the stored tree, as the API would.
const listLeaf = { kind: 'leaf', leaf: { source: 'contact_lists', contact_list: { operator: 'in', list_id: 'newsletter', status: 'active' } } }
const andOf = (...leaves: unknown[]) => ({ kind: 'branch', branch: { operator: 'and', leaves } })

const SEGMENT_SEEDS = [
  {
    id: 'clients-enterprise',
    name: 'Clients Enterprise',
    color: 'purple',
    users_count: 87,
    tree: andOf({ kind: 'leaf', leaf: { source: 'companies', company: { operator: 'in', scope: 'any', filters: [{ field_name: 'custom_string_1', field_type: 'string', operator: 'equals', string_values: ['Enterprise'] }] } } })
  },
  {
    id: 'sans-entreprise',
    name: 'Contacts sans entreprise',
    color: 'orange',
    users_count: 1342,
    tree: andOf({ kind: 'leaf', leaf: { source: 'companies', company: { operator: 'not_in', scope: 'any' } } }, listLeaf)
  },
  { id: 'sante-decideurs', name: 'Décideurs santé', color: 'blue', users_count: 214, tree: andOf(listLeaf) }
]

// The members of « Décideurs santé », as the design's segment view lists them.
const SEGMENT_MEMBERS: Record<string, string[]> = {
  'sante-decideurs': [CLAIRE, 'thomas.petit@rhone-sante.fr', 'pauline.morel@rhone-sante.fr'],
  'clients-enterprise': [CLAIRE]
}

export interface SegmentsStore {
  segments: (typeof SEGMENT_SEEDS)[number][]
  /** The bodies of the segment writes, in order. */
  writes: { endpoint: string; body: Record<string, unknown> }[]
}

/**
 * Serves the segments of the companies design over mockCompanies, which must be called first: the
 * segments list, a segment, its members in contacts.list, its count and its writes.
 */
export async function mockCompanySegments(page: Page, companies: CompaniesStore): Promise<SegmentsStore> {
  const store: SegmentsStore = { segments: SEGMENT_SEEDS.map((s) => structuredClone(s)), writes: [] }
  const full = (s: SegmentsStore['segments'][number]) => ({
    ...s,
    timezone: 'Europe/Paris',
    version: 1,
    status: 'active',
    db_created_at: '2026-10-02T09:00:00Z',
    db_updated_at: '2026-11-12T09:00:00Z'
  })
  await page.route('https://localapi.notifuse.com:4000/**', async (route: Route) => {
    const request = route.request()
    if (request.resourceType() !== 'fetch' && request.resourceType() !== 'xhr') return route.fallback()
    const url = new URL(request.url())
    const path = url.pathname
    const body = (request.postDataJSON() ?? {}) as Record<string, unknown>

    if (path.endsWith('/api/segments.list')) return route.fulfill(json({ segments: store.segments.map(full) }))
    if (path.endsWith('/api/segments.get')) {
      const segment = store.segments.find((s) => s.id === url.searchParams.get('id'))
      return segment ? route.fulfill(json({ segment: full(segment) })) : route.fulfill(notFound('segment not found'))
    }
    if (path.endsWith('/api/segments.preview')) {
      return route.fulfill(json({ emails: [], total_count: 214, limit: 0, generated_sql: '', sql_args: [] }))
    }
    if (path.endsWith('/api/segments.create') || path.endsWith('/api/segments.update')) {
      const endpoint = path.endsWith('create') ? 'segments.create' : 'segments.update'
      store.writes.push({ endpoint, body })
      const { workspace_id: _ws, timezone: _tz, ...fields } = body as Record<string, unknown> & SegmentsStore['segments'][number]
      const index = store.segments.findIndex((s) => s.id === body.id)
      const next = { users_count: 214, ...(index >= 0 ? store.segments[index] : {}), ...fields } as SegmentsStore['segments'][number]
      if (index >= 0) store.segments[index] = next
      else store.segments.push(next)
      return route.fulfill(json({ segment: full(next) }))
    }
    if (path.endsWith('/api/contacts.list')) {
      const segmentId = url.searchParams.getAll('segments[]')[0]
      if (!segmentId) return route.fallback()
      const members = SEGMENT_MEMBERS[segmentId] ?? []
      const contacts = PEOPLE.filter((p) => members.includes(p.email)).map((p) => ({
        ...contactOf(companies, p),
        contact_segments: Object.entries(SEGMENT_MEMBERS)
          .filter(([, emails]) => emails.includes(p.email))
          .map(([id]) => ({ segment_id: id, version: 1, matched_at: '2026-11-12T09:00:00Z' }))
      }))
      contacts.sort((a, b) => members.indexOf(a.email) - members.indexOf(b.email))
      return route.fulfill(json({ contacts, total: contacts.length, next_cursor: null }))
    }
    return route.fallback()
  })
  return store
}
