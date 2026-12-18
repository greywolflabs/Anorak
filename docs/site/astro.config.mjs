import {defineConfig} from 'astro/config';
import starlight from '@astrojs/starlight';
import starlightLinksValidator from 'starlight-links-validator';

// DOCS_SITE and DOCS_BASE build the development repo's preview, served under a base (ci.yml) and kept out of search engines
const base = process.env.DOCS_BASE;
const site = process.env.DOCS_SITE || 'https://docs.anorak.sh';
const og = new URL(`${(base ?? '').replace(/\/$/, '')}/og.png`, site).href; // share image for every page

export default defineConfig({
  site,
  base,
  integrations: [
    starlight({
      title: 'Anorak',
      description: 'Docs for Anorak: self-hosted Git with AI agents that code, review and fix their own work. Open source, built on Gitea.',
      logo: {src: './src/assets/logo.svg'},
      customCss: ['./src/styles/theme.css'],
      components: {SocialIcons: './src/components/SocialIcons.astro'}, // adds the link back to anorak.sh
      head: [
        {tag: 'meta', attrs: {property: 'og:image', content: og}},
        {tag: 'meta', attrs: {property: 'og:image:alt', content: 'Anorak. Self-hosted Git with AI agents that code, review and fix their own work.'}},
        {tag: 'meta', attrs: {name: 'twitter:image', content: og}},
        ...(base ? [{tag: 'meta', attrs: {name: 'robots', content: 'noindex'}}] : []),
      ],
      social: [{icon: 'github', label: 'GitHub', href: 'https://github.com/greywolflabs/Anorak'}],
      editLink: {baseUrl: 'https://github.com/greywolflabs/Anorak/edit/main/docs/site/'},
      sidebar: [
        {label: 'Start here', items: [{slug: 'getting-started'}, {slug: 'install-and-upgrade'}]},
        {
          label: 'AI',
          items: [
            {
              label: 'AI workspace',
              items: [{slug: 'ai-workspace'}, {slug: 'ai-workspace/changes'}, {slug: 'ai-workspace/linked-issues'}, {slug: 'ai-workspace/issues-and-epics'}, {slug: 'ai-workspace/repos'}, {slug: 'ai-workspace/sharing'}, {slug: 'ai-workspace/memory'}, {slug: 'ai-workspace/activity'}],
            },
            {slug: 'agent-permissions'},
            {slug: 'agent-hosts'},
            {slug: 'terminal'},
          ],
        },
        {
          label: 'Drive',
          items: [{slug: 'drive'}, {slug: 'drive/agents'}, {slug: 'drive/outside-sources'}, {slug: 'drive/mount'}, {slug: 'drive/shares'}, {slug: 'drive/more'}],
        },
        {
          label: 'Pipelines',
          items: [
            {slug: 'pipelines'},
            {label: 'Traditional pipelines', items: [{slug: 'pipelines/workflows'}]},
            {
              label: 'Anorak pipelines',
              items: [{slug: 'pipelines/anorak'}, {slug: 'pipelines/build'}, {slug: 'pipelines/starts'}, {slug: 'pipelines/nodes'}, {slug: 'pipelines/mcp-tools'}],
            },
            {label: 'Shared pipeline repositories', items: [{slug: 'pipelines/repositories'}, {slug: 'pipelines/shared'}]},
            {slug: 'pipelines/runs'},
          ],
        },
        {
          label: 'Runners',
          items: [{label: 'Runner templates', items: [{slug: 'runner-templates'}, {slug: 'runner-templates/files'}]}],
        },
        {label: 'More', items: [{slug: 'phone-app'}, {slug: 'differences'}]},
      ],
      plugins: base ? [] : [starlightLinksValidator()], // links are checked by the build at the root
    }),
  ],
});
