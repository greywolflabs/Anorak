import {env} from 'node:process';
import {test, expect} from '@playwright/test';
import {apiDeleteUser, login, logout, randomString} from './utils.ts';

test('an invite link makes one account and signs it in', async ({page, request}) => {
  const name = `e2e-invite-${randomString(8)}`;
  const email = `${name}@${env.GITEA_TEST_E2E_DOMAIN}`;
  await login(page);
  await page.goto('/-/admin/users/invites');
  await page.getByLabel('Only for this email (optional)').fill(email);
  await page.getByRole('button', {name: 'Create invite link'}).click();
  const link = new URL(await page.getByLabel('Invite link', {exact: true}).inputValue()).pathname;

  await logout(page);
  await page.goto(link);
  await expect(page.getByLabel('Email Address')).toHaveValue(email);
  await expect(page.getByLabel('Username')).toHaveValue(name);
  await page.getByLabel('Password', {exact: true}).fill('password123!');
  await page.getByLabel('Confirm Password').fill('password123!');
  await page.getByRole('button', {name: 'Register Account'}).click();
  await expect(page.getByText('Account was successfully created. Welcome!')).toBeVisible();

  await logout(page);
  await page.goto(link);
  await expect(page.getByText('This invite link has been used.')).toBeVisible();
  await apiDeleteUser(request, name);
});
