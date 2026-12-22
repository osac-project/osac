import { cleanup, render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes, useLocation, useNavigate } from 'react-router-dom';
import AIGridContextProvider from './AIGridContextProvider';
import AIGridRoutes from './AIGridRoutes';
import { clusterId, type ClusterView } from '../pages/clusters/clusterView';
import './OverviewPage';
import '../pages/models/ModelDetailsPage';

const overview = '/extensions/ai-grid/overview';
const model = {
  id: 'vision/model +',
  metadata: { annotations: { 'openshift.io/display-name': 'Vision model' } },
  status: { placement: { selectedClusters: ['site-a'] } },
};
const modelDetails = '/extensions/ai-grid/models/view/vision%2Fmodel%20%2B';
const selection = `${overview}?model=vision%2Fmodel%20%2B`;
const clusters = [
  { id: 'site-a', status: { aiGridMember: true, location: { latitude: 30, longitude: 70 } } },
  { id: 'site-b', status: { aiGridMember: true, location: { latitude: 40, longitude: 80 } } },
];

vi.mock('../pages/grid/GridFleetMap', () => ({
  GridFleetMap: ({
    clusters,
    onSelect,
  }: {
    clusters: Pick<ClusterView, 'name' | 'registration'>[];
    onSelect: (name: string) => void;
  }) => (
    <div aria-label="AI grid map of clusters">
      {clusters.map((cluster) => (
        <button
          key={clusterId(cluster)}
          onClick={() => onSelect(clusterId(cluster))}
        >{`Map pin ${cluster.name}`}</button>
      ))}
    </div>
  ),
}));

const History = () => {
  const navigate = useNavigate();
  const { pathname, search } = useLocation();
  return (
    <>
      <output aria-label="Current location">{pathname + search}</output>
      <button onClick={() => navigate(-1)}>Browser Back</button>
      <button onClick={() => navigate(1)}>Browser Forward</button>
    </>
  );
};

const setup = (initialPath: string, listModels = () => Response.json({ items: [model] }), apiRouting?: string) => {
  const publicModels = '/api/fulfillment/osac.public.v1.Models';
  vi.stubGlobal('fetch', async (url: string, request?: RequestInit) => {
    const { pathname, searchParams } = new URL(url, window.location.origin);
    const prefix = '/api/plugin/ai-grid-provider-console';
    switch (pathname) {
      case `${prefix}/api/v1/user`:
        return Response.json({ data: { username: 'tester', groups: [], isProviderAdmin: true } });
      case `${prefix}/api/v1/provider-config`:
        return Response.json({ data: { fakeBackend: true, apiRouting } });
      case '/api/fulfillment/osac.private.v1.WorkloadClusters/List':
        return Response.json({
          items: [
            {
              id: 'registration-1',
              spec: {
                clusterTypes: ['CLUSTER_TYPE_MAAS_SPOKE'],
                maasSpokeConfig: { managedCluster: { name: 'site-a', labels: { location: 'desired-site' } } },
              },
              status: {
                maasSpokeStatus: {
                  managedCluster: {
                    aiGridMember: true,
                    state: 'MANAGED_CLUSTER_STATE_READY',
                    locationLabel: 'observed-site',
                    location: { siteName: 'Observed site', latitude: 30, longitude: 70, source: 'ANNOTATIONS' },
                  },
                },
              },
            },
          ],
        });
      case `${prefix}/ai_grid.v1.Clusters/List`:
        return Response.json({ items: clusters });
      case `${prefix}/ai_grid.v1.Models/List`:
        if (apiRouting) throw new Error('Overview must use the selected Fulfillment Models API.');
        return listModels();
      case `${publicModels}/List`:
        return listModels();
      case `${prefix}/ai_grid.v1.Models/Get`:
      case `${publicModels}/Get`:
        expect(searchParams.get('message') ?? (await new Response(request?.body).text())).toBe(
          JSON.stringify({ id: model.id }),
        );
        return Response.json({ object: model });
      case `${prefix}/ai_grid.v1.Subscriptions/List`:
        return Response.json({ items: [] });
      default:
        throw new Error(`Unexpected request to ${pathname}`);
    }
  });

  return render(
    <MemoryRouter initialEntries={[initialPath]}>
      <AIGridContextProvider>
        <History />
        <Routes>
          <Route path="/extensions/ai-grid/*" element={<AIGridRoutes />} />
        </Routes>
      </AIGridContextProvider>
    </MemoryRouter>,
  );
};

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

it('opens a model deployment on Overview and returns to its details inside the plugin', async () => {
  const user = userEvent.setup();
  setup(modelDetails);

  const mapLink = await screen.findByRole('link', { name: 'View on the AI grid map' });
  expect(mapLink).toHaveAttribute('href', selection);
  await user.click(mapLink);
  expect(await screen.findByRole('heading', { name: 'Model configuration' })).toBeVisible();
  expect(screen.getByRole('button', { name: 'Map pin site-a' })).toBeVisible();
  expect(screen.queryByRole('button', { name: 'Map pin site-b' })).not.toBeInTheDocument();

  const detailsLink = screen.getByRole('link', { name: 'View model details' });
  expect(detailsLink).toHaveAttribute('href', modelDetails);
  await user.click(detailsLink);
  expect(await screen.findByRole('heading', { level: 1, name: 'Vision model' })).toBeVisible();
  await user.click(screen.getByRole('button', { name: 'Browser Back' }));
  expect(await screen.findByRole('heading', { name: 'Model configuration' })).toBeVisible();
  expect(screen.getByLabelText('Current location')).toHaveTextContent(selection);
  await user.click(screen.getByRole('button', { name: 'Browser Forward' }));
  expect(await screen.findByRole('heading', { level: 1, name: 'Vision model' })).toBeVisible();

  cleanup();
  setup(selection);
  expect(await screen.findByRole('heading', { name: 'Model configuration' })).toBeVisible();
  expect(screen.getByRole('button', { name: 'Map pin site-a' })).toBeVisible();
});

it('keeps cluster pins visible when a model request fails and recovers the bookmarked deployment', async () => {
  let reply = () => Response.json({ code: 'unavailable', message: 'Models are unavailable' }, { status: 503 });
  const user = userEvent.setup();
  setup(selection, () => reply());

  expect(await screen.findByText('Unable to load models')).toBeVisible();
  expect(screen.getByRole('button', { name: 'Map pin site-a' })).toBeVisible();
  expect(screen.getByRole('button', { name: 'Map pin site-b' })).toBeVisible();
  reply = () => Response.json({ items: [model] });
  await user.click(screen.getByRole('button', { name: 'Refresh' }));
  expect(await screen.findByRole('heading', { name: 'Model configuration' })).toBeVisible();
  expect(screen.queryByRole('button', { name: 'Map pin site-b' })).not.toBeInTheDocument();
  expect(screen.getByLabelText('Current location')).toHaveTextContent(selection);
});

it('returns to the cluster map when a bookmarked model is no longer listed', async () => {
  setup(`${overview}?model=deleted-model`);

  expect(await screen.findByText('Model not found')).toBeVisible();
  expect(screen.getByRole('button', { name: 'Map pin site-a' })).toBeVisible();
  expect(screen.getByRole('button', { name: 'Map pin site-b' })).toBeVisible();
  expect(screen.queryByRole('link', { name: 'View model details' })).not.toBeInTheDocument();
});

it('shows an empty model catalog and allows switching back to cluster pins', async () => {
  const user = userEvent.setup();
  setup(overview, () => Response.json({ items: [] }));

  const show = within(await screen.findByRole('group', { name: 'Show' }));
  await user.click(show.getByRole('button', { name: 'Models' }));
  expect(screen.getByRole('heading', { name: 'No models' })).toBeVisible();
  await user.click(show.getByRole('button', { name: 'Clusters' }));
  expect(screen.getByRole('button', { name: 'Map pin site-a' })).toBeVisible();
  expect(screen.getByRole('button', { name: 'Map pin site-b' })).toBeVisible();
});

it('recovers the same bookmarked model from Fulfillment without losing cluster pins during a failure', async () => {
  let reply = () => Response.json({ code: 'unavailable', message: 'Models are unavailable' }, { status: 503 });
  setup(selection, () => reply(), '{"models":"fulfillment"}');

  expect(await screen.findByRole('button', { name: 'Map pin site-b' })).toBeVisible();
  expect(await screen.findByText('Unable to load models')).toBeVisible();
  reply = () => Response.json({ total: 1, size: 1, items: [model] });
  await userEvent.click(screen.getByRole('button', { name: 'Refresh' }));
  expect(await screen.findByRole('heading', { name: 'Model configuration' })).toBeVisible();
  expect(screen.getByRole('button', { name: 'Map pin site-a' })).toBeVisible();
  expect(screen.queryByRole('button', { name: 'Map pin site-b' })).toBeNull();
  await userEvent.click(screen.getByRole('link', { name: 'View model details' }));
  expect(await screen.findByRole('heading', { level: 1, name: 'Vision model' })).toBeVisible();
});

it('uses observed Fulfillment cluster inventory on Overview and links by registration ID', async () => {
  setup(overview, undefined, '{"clusters":"fulfillment"}');
  await userEvent.click(await screen.findByRole('button', { name: 'Map pin site-a' }));
  expect(screen.getByRole('link', { name: 'View cluster details' })).toHaveAttribute(
    'href',
    '/extensions/ai-grid/clusters/registration-1?clusterSource=fulfillment',
  );
  expect(screen.getAllByText('Observed site')[0]).toBeVisible();
  expect(screen.queryByText('desired-site')).not.toBeInTheDocument();
  expect(screen.queryByRole('button', { name: 'Map pin site-b' })).not.toBeInTheDocument();
});
