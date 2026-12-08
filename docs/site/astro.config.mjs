import {defineConfig} from 'astro/config';
import starlight from '@astrojs/starlight';
import starlightLinksValidator from 'starlight-links-validator';

// DOCS_SITE and DOCS_BASE build the development repo's preview, served under a base (ci.yml) and kept out of search engines
const base = process.env.DOCS_BASE;

export default defineConfig({
  site: process.env.DOCS_SITE || 'https://docs.anorak.sh',
  base,
  integrations: [
    starlight({
      title: 'Anorak',
      description: 'User docs for Anorak, the self-hosted forge with AI agents and CI pipelines, built on Gitea.',
      logo: {src: './src/assets/logo.svg'},
      customCss: ['./src/styles/theme.css'],
      head: base ? [{tag: 'meta', attrs: {name: 'robots', content: 'noindex'}}] : [],
      social: [{icon: 'github', label: 'GitHub', href: 'https://github.com/greywolflabs/Anorak'}],
      editLink: {baseUrl: 'https://github.com/greywolflabs/Anorak/edit/main/docs/site/'},
      sidebar: [
        {label: 'Start here', items: [{slug: 'getting-started'}, {slug: 'install-and-upgrade'}]},
        {
          label: 'AI',
          items: [
            {
              label: 'AI workspace',
              items: [{slug: 'ai-workspace'}, {slug: 'ai-workspace/changes'}, {slug: 'ai-workspace/linked-issues'}, {slug: 'ai-workspace/issues-and-epics'}, {slug: 'ai-workspace/sharing'}],
            },
            {slug: 'agent-permissions'},
            {slug: 'agent-hosts'},
            {slug: 'terminal'},
          ],
        },
        {
          label: 'Drive',
          items: [{slug: 'drive'}, {slug: 'drive/agents'}, {slug: 'drive/outside-sources'}, {slug: 'drive/mount'}, {slug: 'drive/more'}],
        },
        {
          label: 'Pipelines',
          items: [
            {slug: 'pipelines'},
            {slug: 'pipelines/build'},
            {slug: 'pipelines/repositories'},
            {slug: 'pipelines/starts'},
            {slug: 'pipelines/runs'},
            {slug: 'pipelines/nodes'},
            {slug: 'pipelines/mcp-tools'},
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
