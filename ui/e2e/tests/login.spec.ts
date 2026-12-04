import {bearer} from '../fixtures/auth';
import {expect, test} from '../fixtures/test';

// Exercises the login page itself, so it must start unauthenticated.
test.use({storageState: {cookies: [], origins: []}});

test('logs in with a client token and lands on the Overview dashboard', async ({page, loginPage}) => {
    await loginPage.goto();
    await loginPage.loginWithToken(bearer());
    // The console's home is the Overview dashboard.
    await expect(page).toHaveURL(/\/dashboard\b/);
    // The current navigation entry confirms we are authenticated, not bounced back to login.
    await expect(page.getByRole('navigation', {name: 'Primary navigation'}).getByRole('link', {name: 'Overview'})).toHaveAttribute('aria-current', 'page');
});

test('logout clears the session', async ({page, context, loginPage}) => {
    const hasAuthCookie = async () => (await context.cookies()).some(c => c.name === 'authorization');

    await loginPage.goto();
    await loginPage.loginWithToken(bearer());
    await expect(page).toHaveURL(/\/dashboard\b/);
    expect(await hasAuthCookie()).toBe(true);

    await loginPage.goto();
    const baseHRef = await page.locator('base').getAttribute('href');
    expect(baseHRef).not.toBeNull();
    const postLogoutURL = new URL(baseHRef!, page.url()).toString();
    // The page navigates as soon as the response arrives, which discards its
    // body, so read the response on its way through instead.
    let logout: {status: number; url: string; redirect: string} | undefined;
    await page.route('**/auth/logout', async route => {
        const response = await route.fetch();
        logout = {status: response.status(), url: response.url(), redirect: (await response.json()).redirect};
        await route.fulfill({response});
    });
    await loginPage.logout();
    await expect.poll(() => logout).toBeDefined();
    expect(logout!.status).toBe(200);
    expect(new URL(logout!.redirect, logout!.url).toString()).toBe(postLogoutURL);
    // Logout deletes the authorization cookie regardless of server auth mode.
    await expect.poll(hasAuthCookie).toBe(false);
});
