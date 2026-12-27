import { useEffect } from "react";
import { readPeriodParam, type StatsPeriodParam } from "./components/automations/stats/periodParam";
import {
  createRootRoute,
  createRoute,
  redirect,
  useParams,
  useNavigate,
} from "@tanstack/react-router";
import { RootLayout } from "./layouts/RootLayout";
import { WorkspaceLayout } from "./layouts/WorkspaceLayout";
import { parseSignInReturnTo, type SignInReturnTo } from "./components/two_factor/signInAgain";
import { validateTransactionalSearch } from "./components/transactional/transactionalSearch";
import { validateDashboardSearch } from "./components/analytics/dashboardSearch";
import {
  DATE_PRESETS,
  type ComparisonMode,
  type DatePreset,
} from "./components/web_analytics/lib/types";
import { parseMinSessions } from "./components/web_analytics/lib/minSessions";
import {
  WEB_ANALYTICS_TABS,
  type WebAnalyticsSearch,
} from "./components/web_analytics/context";
import { createRouter, lazyRouteComponent } from "@tanstack/react-router";
import { PagePending } from "./layouts/PagePending";
import { adaptiveRouteComponent } from "./mobile/adaptiveRoute";
import type { TrackingConsentFilter } from "./services/api/contacts";
import {
  parseBlogSearch,
  parseFileManagerSearch,
  parseSettingsSearch,
  parseTemplatesSearch,
} from "./lib/searchParams";
import { DEFAULT_SETTINGS_SECTION } from "./components/settings/SettingsSidebar";
import { parseLogsSearch } from "./components/logs/logsSearch";
export type { LogsSearch } from "./components/logs/logsSearch";

// Every page loads on demand, the first time it is visited, so the entry chunk holds only the
// layouts, the router and what they share: the editors, the settings and each screen stay out of it.
const SignInPage = lazyRouteComponent(() => import("./pages/SignInPage"), "SignInPage");
const LogoutPage = lazyRouteComponent(() => import("./pages/LogoutPage"), "LogoutPage");
const AcceptInvitationPage = lazyRouteComponent(() => import("./pages/AcceptInvitationPage"), "AcceptInvitationPage");
const OAuthAuthorizePage = lazyRouteComponent(() => import("./pages/OAuthAuthorizePage"), "OAuthAuthorizePage");
const AccountSecurityPage = lazyRouteComponent(() => import("./pages/AccountSecurityPage"), "AccountSecurityPage");
const CreateWorkspacePage = lazyRouteComponent(() => import("./pages/CreateWorkspacePage"), "CreateWorkspacePage");
const DashboardPage = lazyRouteComponent(() => import("./pages/DashboardPage"), "DashboardPage");
const WorkspaceSettingsPage = lazyRouteComponent(() => import("./pages/WorkspaceSettingsPage"), "WorkspaceSettingsPage");
const ContactsPage = lazyRouteComponent(() => import("./pages/ContactsPage"), "ContactsPage");
const CompaniesPage = lazyRouteComponent(() => import("./pages/CompaniesPage"), "CompaniesPage");
const FileManagerPage = lazyRouteComponent(() => import("./pages/FileManagerPage"), "FileManagerPage");
const TemplatesPage = lazyRouteComponent(() => import("./pages/TemplatesPage"), "TemplatesPage");
const BroadcastsPage = lazyRouteComponent(() => import("./pages/BroadcastsPage"), "BroadcastsPage");
const AutomationsPage = lazyRouteComponent(() => import("./pages/AutomationsPage"), "AutomationsPage");
const TransactionalNotificationsPage = lazyRouteComponent(() => import("./pages/TransactionalNotificationsPage"), "TransactionalNotificationsPage");
const LogsPage = lazyRouteComponent(() => import("./pages/LogsPage"), "LogsPage");
const AnalyticsPage = lazyRouteComponent(() => import("./pages/AnalyticsPage"), "AnalyticsPage");
const WebAnalyticsPage = lazyRouteComponent(() => import("./pages/WebAnalyticsPage"), "WebAnalyticsPage");
const WebAnalyticsLivePage = lazyRouteComponent(() => import("./pages/WebAnalyticsLivePage"), "WebAnalyticsLivePage");
const DebugSegmentPage = lazyRouteComponent(() => import("./pages/DebugSegmentPage"), "DebugSegmentPage");
const BlogPage = lazyRouteComponent(() => import("./pages/BlogPage"), "BlogPage");
const SetupWizard = lazyRouteComponent(() => import("./pages/SetupWizard"));
const MobileDashboardPage = lazyRouteComponent(() => import("./mobile/pages/MobileDashboardPage"), "MobileDashboardPage");
const MobileBroadcastsPage = lazyRouteComponent(() => import("./mobile/pages/MobileBroadcastsPage"), "MobileBroadcastsPage");
const MobileContactsPage = lazyRouteComponent(() => import("./mobile/pages/MobileContactsPage"), "MobileContactsPage");
const MobileLogsPage = lazyRouteComponent(() => import("./mobile/pages/MobileLogsPage"), "MobileLogsPage");
const MobileAutomationsPage = lazyRouteComponent(() => import("./mobile/pages/MobileAutomationsPage"), "MobileAutomationsPage");
const MobileTransactionalPage = lazyRouteComponent(() => import("./mobile/pages/MobileTransactionalPage"), "MobileTransactionalPage");
const MobileWebAnalyticsPage = lazyRouteComponent(() => import("./mobile/pages/MobileWebAnalyticsPage"), "MobileWebAnalyticsPage");
const MobileWebAnalyticsLivePage = lazyRouteComponent(() => import("./mobile/pages/MobileWebAnalyticsLivePage"), "MobileWebAnalyticsLivePage");

// A workspace page on a phone: its mobile view, or a notice that it is for a computer (src/mobile).
const AdaptiveDashboardPage = adaptiveRouteComponent({ desktop: AnalyticsPage, mobile: MobileDashboardPage });
const AdaptiveBroadcastsPage = adaptiveRouteComponent({ desktop: BroadcastsPage, mobile: MobileBroadcastsPage });
const AdaptiveAutomationsPage = adaptiveRouteComponent({ desktop: AutomationsPage, mobile: MobileAutomationsPage });
const AdaptiveFileManagerPage = adaptiveRouteComponent({ desktop: FileManagerPage });
const AdaptiveTransactionalNotificationsPage = adaptiveRouteComponent({ desktop: TransactionalNotificationsPage, mobile: MobileTransactionalPage });
const AdaptiveLogsPage = adaptiveRouteComponent({ desktop: LogsPage, mobile: MobileLogsPage });
const AdaptiveContactsPage = adaptiveRouteComponent({ desktop: ContactsPage, mobile: MobileContactsPage });
const AdaptiveCompaniesPage = adaptiveRouteComponent({ desktop: CompaniesPage });
const AdaptiveWorkspaceSettingsPage = adaptiveRouteComponent({ desktop: WorkspaceSettingsPage });
const AdaptiveTemplatesPage = adaptiveRouteComponent({ desktop: TemplatesPage });
const AdaptiveWebAnalyticsLivePage = adaptiveRouteComponent({ desktop: WebAnalyticsLivePage, mobile: MobileWebAnalyticsLivePage });
const AdaptiveWebAnalyticsPage = adaptiveRouteComponent({ desktop: WebAnalyticsPage, mobile: MobileWebAnalyticsPage });
const AdaptiveDebugSegmentPage = adaptiveRouteComponent({ desktop: DebugSegmentPage });
const AdaptiveBlogPage = adaptiveRouteComponent({ desktop: BlogPage });

export interface ContactsSearch {
  email?: string;
  external_id?: string;
  first_name?: string;
  last_name?: string;
  full_name?: string;
  phone?: string;
  country?: string;
  language?: string;
  list_id?: string;
  contact_list_status?: string;
  tracking_opens_consent?: TrackingConsentFilter;
  tracking_clicks_consent?: TrackingConsentFilter;
  /** Legacy filter: contacts in any of these segments (a chip). */
  segments?: string[];
  /** The segment view; sent to the API as segments=[segment_id]. */
  segment_id?: string;
  /** Unified search on email, names and external ID. */
  search?: string;
  /** Contacts linked to this company (a chip). */
  company_id?: string;
  /** Email of the contact whose sheet is open. */
  contact?: string;
  limit?: number;
}

const CONTACTS_DEFAULT_LIMIT = 50;
const CONTACTS_MAX_LIMIT = 10000;

// The default search parser JSON.parses each value, so ?search=123 arrives as a number and
// ?x=a&x=b as an array: every contacts parameter is read back as one string.
function searchText(value: unknown): string | undefined {
  const single = Array.isArray(value) ? value[0] : value;
  if (single === undefined || single === null) return undefined;
  const text = String(single);
  return text.trim() === "" ? undefined : text;
}

function contactsLimit(value: unknown): number {
  const limit = Math.floor(Number(value));
  if (!Number.isFinite(limit) || limit < 1) return CONTACTS_DEFAULT_LIMIT;
  return Math.min(limit, CONTACTS_MAX_LIMIT);
}

const trackingConsentFilters: readonly TrackingConsentFilter[] = ["granted", "denied", "unknown"];

// An unknown value would make the API refuse the whole list request.
function trackingConsentFilter(value: unknown): TrackingConsentFilter | undefined {
  return trackingConsentFilters.find((v) => v === value);
}

export interface SignInSearch {
  email?: string;
  // Where to go once signed in: the account security page, or the MCP connection page of one
  // request (signInAgain.ts). Any other value is dropped.
  return_to?: SignInReturnTo;
  // OIDC failure flag (non-secret enum). The success one-time code arrives in the
  // URL fragment (#oidc_code=…), which is NOT a search param, so it is not listed here.
  oidc_error?: string;
}

export interface AcceptInvitationSearch {
  token?: string;
}

export interface BroadcastsSearch {
  status?: string;
  q?: string;
  /** Opens the detail page of this broadcast. */
  broadcast?: string;
  /** Opens the composer: `new`, or the id of a draft or scheduled broadcast. */
  compose?: string;
}

/**
 * Repeated query keys (?status=a&status=b) parse to arrays; coerce to a single value, trim, and
 * drop empties so the page always sees a clean string or undefined. An identifier made of digits
 * is parsed as a number by the router, and read back as text.
 */
export function validateBroadcastsSearch(search: Record<string, unknown>): BroadcastsSearch {
  const normalize = (value: unknown, numbers = false): string | undefined => {
    const single = Array.isArray(value) ? value[0] : value;
    const text = numbers && typeof single === "number" && Number.isFinite(single) ? String(single) : single;
    if (typeof text !== "string") return undefined;
    const trimmed = text.trim();
    return trimmed === "" ? undefined : trimmed;
  };
  return {
    status: normalize(search.status),
    q: normalize(search.q),
    broadcast: normalize(search.broadcast, true),
    compose: normalize(search.compose, true),
  };
}

export type { BlogSearch, FileManagerSearch, TemplatesSearch } from "./lib/searchParams";

export type AutomationStatusFilter = "live" | "paused" | "draft";

export interface AutomationsSearch {
  status?: AutomationStatusFilter;
  q?: string;
  /** Opens the editor: `new`, or an automation id. */
  automation?: string;
  /** 1 when the editor shows each step's results. A number: a string that parses as JSON is written quoted. */
  stats?: 1;
  /** The period of those results: 7 days or all time; 30 days without it. */
  period?: StatsPeriodParam;
}

const AUTOMATION_STATUS_FILTERS: AutomationStatusFilter[] = ["live", "paused", "draft"];

/** The automations search, normalised like the broadcasts one; an unknown status or stats is dropped. */
export function validateAutomationsSearch(search: Record<string, unknown>): AutomationsSearch {
  const plain = validateBroadcastsSearch({ status: search.status, q: search.q, broadcast: search.automation });
  const status = AUTOMATION_STATUS_FILTERS.find((value) => value === plain.status);
  const rawStats = Array.isArray(search.stats) ? search.stats[0] : search.stats;
  const rawPeriod = Array.isArray(search.period) ? search.period[0] : search.period;
  return {
    status,
    q: plain.q,
    automation: plain.broadcast,
    stats: rawStats === 1 || rawStats === "1" ? 1 : undefined,
    period: readPeriodParam(rawPeriod),
  };
}

// Create the root route
const rootRoute = createRootRoute({
  component: RootLayout,
});

// Create the index route
const indexRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/console/",
  component: DashboardPage,
});

// Create the signin route
const signinRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/console/signin",
  component: SignInPage,
  validateSearch: (search: Record<string, unknown>): SignInSearch => ({
    email: search.email as string | undefined,
    oidc_error:
      typeof search.oidc_error === "string" ? search.oidc_error : undefined,
    return_to: parseSignInReturnTo(search.return_to),
  }),
});

export interface OAuthAuthorizeSearch {
  request?: string;
}

/**
 * The request ID of the MCP connection page. A free-text value: the router reads `?request=123`
 * as a number, which is read back as text.
 */
export function validateOAuthAuthorizeSearch(search: Record<string, unknown>): OAuthAuthorizeSearch {
  const value = Array.isArray(search.request) ? search.request[0] : search.request;
  if (typeof value === "number" && Number.isFinite(value)) return { request: String(value) };
  if (typeof value !== "string") return {};
  const trimmed = value.trim();
  return trimmed === "" ? {} : { request: trimmed };
}

// The MCP connection page, outside any workspace and open without a session: an application sent
// the browser here through GET /oauth/authorize.
const oauthAuthorizeRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/console/oauth/authorize",
  component: OAuthAuthorizePage,
  validateSearch: validateOAuthAuthorizeSearch,
});

// Account security, outside any workspace: the page a session lands on when the instance
// requires two-factor authentication and it has not passed it.
const accountSecurityRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/console/account/security",
  component: AccountSecurityPage,
});

// Create the logout route
const logoutRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/console/logout",
  component: LogoutPage,
});

// Create the setup wizard route
const setupRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/console/setup",
  component: SetupWizard,
});

// Create the accept invitation route
const acceptInvitationRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/console/accept-invitation",
  component: AcceptInvitationPage,
  validateSearch: (
    search: Record<string, unknown>,
  ): AcceptInvitationSearch => ({
    token: search.token as string | undefined,
  }),
});

// Create the workspace create route
const workspaceCreateRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/console/workspace/create",
  component: CreateWorkspacePage,
});

// Create the workspace route
const workspaceRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/console/workspace/$workspaceId",
  component: WorkspaceLayout,
});

// Create the default workspace route (redirects to analytics/dashboard)
const workspaceIndexRoute = createRoute({
  getParentRoute: () => workspaceRoute,
  path: "/",
  component: AdaptiveDashboardPage,
  validateSearch: validateDashboardSearch,
});

// Create workspace child routes
const workspaceBroadcastsRoute = createRoute({
  getParentRoute: () => workspaceRoute,
  path: "/broadcasts",
  component: AdaptiveBroadcastsPage,
  staticData: { unpinSidebar: true },
  validateSearch: validateBroadcastsSearch,
});

const workspaceAutomationsRoute = createRoute({
  getParentRoute: () => workspaceRoute,
  path: "/automations",
  component: AdaptiveAutomationsPage,
  validateSearch: validateAutomationsSearch,
});

// The lists live in the Contacts page's rail now.
const workspaceListsRoute = createRoute({
  getParentRoute: () => workspaceRoute,
  path: "/lists",
  staticData: { layout: "rail" },
  beforeLoad: ({ params }) => {
    throw redirect({
      to: "/console/workspace/$workspaceId/contacts",
      params: { workspaceId: params.workspaceId },
      replace: true,
    });
  },
});

export const workspaceFileManagerRoute = createRoute({
  getParentRoute: () => workspaceRoute,
  path: "/file-manager",
  component: AdaptiveFileManagerPage,
  staticData: { layout: "rail" },
  validateSearch: parseFileManagerSearch,
});

const workspaceTransactionalNotificationsRoute = createRoute({
  getParentRoute: () => workspaceRoute,
  path: "/transactional-notifications",
  component: AdaptiveTransactionalNotificationsPage,
  validateSearch: validateTransactionalSearch,
});

export const workspaceLogsRoute = createRoute({
  getParentRoute: () => workspaceRoute,
  path: "/logs",
  component: AdaptiveLogsPage,
  validateSearch: parseLogsSearch,
});

export const workspaceContactsRoute = createRoute({
  getParentRoute: () => workspaceRoute,
  path: "/contacts",
  component: AdaptiveContactsPage,
  staticData: { layout: "rail", unpinSidebar: true },
  validateSearch: (search: Record<string, unknown>): ContactsSearch => {
    const listId = searchText(search.list_id);
    const segments = (Array.isArray(search.segments) ? search.segments : [search.segments])
      .map(searchText)
      .filter((id): id is string => id !== undefined);
    return {
      email: searchText(search.email),
      external_id: searchText(search.external_id),
      first_name: searchText(search.first_name),
      last_name: searchText(search.last_name),
      full_name: searchText(search.full_name),
      phone: searchText(search.phone),
      country: searchText(search.country),
      language: searchText(search.language),
      list_id: listId,
      contact_list_status: searchText(search.contact_list_status),
      tracking_opens_consent: trackingConsentFilter(search.tracking_opens_consent),
      tracking_clicks_consent: trackingConsentFilter(search.tracking_clicks_consent),
      segments: segments.length > 0 ? segments : undefined,
      // A list and a segment are both views: the list wins.
      segment_id: listId ? undefined : searchText(search.segment_id),
      search: searchText(search.search),
      company_id: searchText(search.company_id),
      contact: searchText(search.contact),
      limit: contactsLimit(search.limit),
    };
  },
  // A link with one segment and no other view (the former segment filter) opens that
  // segment's view.
  beforeLoad: ({ params, search }) => {
    if (search.segments?.length === 1 && !search.list_id && !search.segment_id) {
      throw redirect({
        to: "/console/workspace/$workspaceId/contacts",
        params: { workspaceId: params.workspaceId },
        search: { ...search, segments: undefined, segment_id: search.segments[0] },
        replace: true,
      });
    }
  },
});

export interface CompaniesSearch {
  /** The company whose sheet is open. */
  company?: string;
}

export const workspaceCompaniesRoute = createRoute({
  getParentRoute: () => workspaceRoute,
  path: "/companies",
  component: AdaptiveCompaniesPage,
  // The same screen as Contacts: its rail, and one entry of the sidebar.
  staticData: { layout: "rail", unpinSidebar: true },
  validateSearch: (search: Record<string, unknown>): CompaniesSearch => ({
    company: searchText(search.company),
  }),
});

// eslint-disable-next-line react-refresh/only-export-components -- Internal redirect component
const WorkspaceSettingsRedirect = () => {
  const { workspaceId } = useParams({
    from: "/console/workspace/$workspaceId/settings",
  });
  const navigate = useNavigate();

  useEffect(() => {
    navigate({
      to: "/console/workspace/$workspaceId/settings/$section",
      params: { workspaceId, section: DEFAULT_SETTINGS_SECTION },
      replace: true,
    });
  }, [workspaceId, navigate]);

  return null;
};

const workspaceSettingsRedirectRoute = createRoute({
  getParentRoute: () => workspaceRoute,
  path: "/settings",
  component: WorkspaceSettingsRedirect,
  // Declared on the redirect too, so the expanded sidebar and the page margin do not flash
  // before the first section takes over.
  staticData: { layout: "rail" },
});

const workspaceSettingsRoute = createRoute({
  getParentRoute: () => workspaceRoute,
  path: "/settings/$section",
  component: AdaptiveWorkspaceSettingsPage,
  validateSearch: parseSettingsSearch,
  staticData: { layout: "rail" },
});

const workspaceTemplatesRoute = createRoute({
  getParentRoute: () => workspaceRoute,
  path: "/templates",
  component: AdaptiveTemplatesPage,
  validateSearch: parseTemplatesSearch,
});

const workspaceAnalyticsRoute = createRoute({
  getParentRoute: () => workspaceRoute,
  path: "/analytics",
  component: AdaptiveDashboardPage,
  validateSearch: validateDashboardSearch,
});

// eslint-disable-next-line react-refresh/only-export-components -- Internal redirect component
const WebAnalyticsRedirect = () => {
  const { workspaceId } = useParams({
    from: "/console/workspace/$workspaceId/web-analytics",
  });
  const navigate = useNavigate();

  useEffect(() => {
    navigate({
      to: "/console/workspace/$workspaceId/web-analytics/$tab",
      params: { workspaceId, tab: "dashboard" },
      replace: true,
    });
  }, [workspaceId, navigate]);

  return null;
};

const workspaceWebAnalyticsRedirectRoute = createRoute({
  getParentRoute: () => workspaceRoute,
  path: "/web-analytics",
  component: WebAnalyticsRedirect,
});

const workspaceWebAnalyticsLiveRoute = createRoute({
  getParentRoute: () => workspaceRoute,
  path: "/web-analytics/live",
  component: AdaptiveWebAnalyticsLivePage,
});

const workspaceWebAnalyticsRoute = createRoute({
  getParentRoute: () => workspaceRoute,
  path: "/web-analytics/$tab",
  component: AdaptiveWebAnalyticsPage,
  // An unknown section used to render the dashboard under whatever URL was
  // typed, so the address bar and the highlighted sidebar entry disagreed.
  // Rewrite it instead, and replace so Back leaves the section entirely.
  beforeLoad: ({ params }) => {
    if (!(WEB_ANALYTICS_TABS as readonly string[]).includes(params.tab)) {
      throw redirect({
        to: "/console/workspace/$workspaceId/web-analytics/$tab",
        params: { workspaceId: params.workspaceId, tab: "dashboard" },
        replace: true,
      });
    }
  },
  // Without coercion a numeric-looking value arrives as a number and the
  // string handling downstream (JSON.parse, split) throws on it.
  validateSearch: (search: Record<string, unknown>): WebAnalyticsSearch => {
    const text = (value: unknown): string | undefined => {
      if (value === undefined || value === null) return undefined;
      const trimmed = String(value).trim();
      return trimmed === "" ? undefined : trimmed;
    };
    const period = text(search.period);
    const comparison = text(search.comparison);

    return {
      period:
        period && DATE_PRESETS.includes(period as DatePreset)
          ? (period as DatePreset)
          : undefined,
      timezone: text(search.timezone),
      comparison:
        comparison === "previous_period" ||
        comparison === "previous_year" ||
        comparison === "none"
          ? (comparison as ComparisonMode)
          : undefined,
      customStart: text(search.customStart),
      customEnd: text(search.customEnd),
      filters: text(search.filters),
      metricFilters: text(search.metricFilters),
      // 1 is a valid floor (none at all); only an absent param means the default.
      minSessions: parseMinSessions(search.minSessions),
      dimensions: text(search.dimensions),
      tag: text(search.tag),
    };
  },
});

const workspaceNewSegmentRoute = createRoute({
  getParentRoute: () => workspaceRoute,
  path: "/debug-segment",
  component: AdaptiveDebugSegmentPage,
});

const workspaceBlogRoute = createRoute({
  getParentRoute: () => workspaceRoute,
  path: "/blog",
  component: AdaptiveBlogPage,
  staticData: { layout: "rail" },
  validateSearch: parseBlogSearch,
});

// Create the router
const routeTree = rootRoute.addChildren([
  indexRoute,
  signinRoute,
  accountSecurityRoute,
  logoutRoute,
  setupRoute,
  acceptInvitationRoute,
  oauthAuthorizeRoute,
  workspaceCreateRoute,
  workspaceRoute.addChildren([
    workspaceIndexRoute,
    workspaceBroadcastsRoute,
    workspaceAutomationsRoute,
    workspaceContactsRoute,
    workspaceCompaniesRoute,
    workspaceListsRoute,
    workspaceTransactionalNotificationsRoute,
    workspaceLogsRoute,
    workspaceFileManagerRoute,
    workspaceSettingsRedirectRoute,
    workspaceSettingsRoute,
    workspaceTemplatesRoute,
    workspaceAnalyticsRoute,
    workspaceWebAnalyticsRedirectRoute,
    workspaceWebAnalyticsLiveRoute,
    workspaceWebAnalyticsRoute,
    workspaceNewSegmentRoute,
    workspaceBlogRoute,
  ]),
]);

// Create and export the router with explicit type
export const router = createRouter({
  routeTree,
  // A hovered link starts loading its page, so the click rarely waits for it.
  defaultPreload: "intent",
  defaultPendingComponent: PagePending,
  // A page cached or quick to load shows no spinner; one that shows stays long enough not to flash.
  defaultPendingMs: 150,
  defaultPendingMinMs: 200,
});

declare module "@tanstack/react-router" {
  interface Register {
    router: typeof router;
  }
  interface StaticDataRouteOption {
    /**
     * The page template WorkspaceLayout lays the route out with: `page` (the default) gets the
     * page padding; `rail`, a page with its own left column (Settings, Blog), lays out its own.
     */
    layout?: "page" | "rail";
    /**
     * A page that needs the width (Contacts, Broadcasts): the sidebar opens unpinned there,
     * whatever the stored choice, and its pin then holds for the visit only.
     */
    unpinSidebar?: boolean;
  }
}
