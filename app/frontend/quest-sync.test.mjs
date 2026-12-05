import assert from 'node:assert/strict';
import fs from 'node:fs';
import vm from 'node:vm';

// Render the real UI with a minimal DOM; never launch Wails or contact a server.
class Element {
    children = [];
    dataset = {};
    className = '';
    textContent = '';
    disabled = false;
    classList = { add() {}, remove() {}, toggle() {} };
    append(...items) { this.children.push(...items); }
    replaceChildren() { this.children = []; }
    addEventListener() {}
}
const flatten = element => [element, ...element.children.flatMap(flatten)];
const elements = new Map();
const getElement = id => {
    if (!elements.has(id)) elements.set(id, new Element());
    return elements.get(id);
};
let requests = 0;
const context = vm.createContext({ console, Date,
    window: { addEventListener() {}, go: { main: { App: {
        ImportQuestProfile: async () => { requests++; },
        CreateQuestCharacterAndImport: async () => { requests++; },
    } } } },
    document: {
        createElement: () => new Element(), getElementById: getElement,
        querySelectorAll: () => flatten(getElement('quest-sync-results')).filter(el => el.className === 'quest-action'),
    },
});
const sourcePath = process.argv[2] || new URL('./dist/app.js', import.meta.url);
vm.runInContext(fs.readFileSync(sourcePath, 'utf8'), context);
context.fixture = {
    ok: true,
    profiles: [
        { profileKey: 'ready', gameMode: 'PVP', foundCount: 1, takenCount: 0, matchedCount: 1, ignoredCount: 0,
            importAvailable: true, firstEventAt: '2026-12-05', lastEventAt: '2026-12-05' },
        { profileKey: 'fresh', gameMode: 'PVE', foundCount: 0, takenCount: 1, importAvailable: false,
            importError: 'server_update_required', firstEventAt: '2026-12-05', lastEventAt: '2026-12-05' },
    ],
    characters: [{ uid: 'pvp', gameMode: 'PVP' }, { uid: 'pve', gameMode: 'PVE' }],
};
for (const language of ['en', 'ru']) {
    vm.runInContext(`lang = '${language}'; questSyncState = fixture; renderQuestProfiles(); setQuestBusy(true); setQuestBusy(false);`, context);
    const cards = getElement('quest-sync-results').children;
    assert.equal(cards.length, 2);
    assert.match(flatten(cards[1]).map(el => el.textContent).join(' '), language === 'en' ? /0 completed.*1 accepted/ : /Завершено: 0.*Принято: 1/);
    for (const [index, card] of cards.entries()) {
        const buttons = flatten(card).filter(el => el.className === 'quest-action');
        assert.equal(buttons.length, 2);
        assert(buttons.every(button => button.disabled === (index === 1)), 'busy=false must preserve import restrictions');
    }
    await vm.runInContext(`runQuestImport('fresh', 'pve')`, context);
    await vm.runInContext(`runQuestCreate('fresh', 'Bear')`, context);
    assert.equal(requests, 0, 'disabled actions must not call Wails bindings');
}
// No matching website PMC: creating may remain available, importing must stay disabled.
context.fixture.characters = [];
vm.runInContext('renderQuestProfiles(); setQuestBusy(true); setQuestBusy(false);', context);
const readyButtons = flatten(getElement('quest-sync-results').children[0]).filter(el => el.className === 'quest-action');
assert.equal(readyButtons.length, 1);
assert.equal(readyButtons[0].disabled, false);
console.log('PASS local quest candidates, EN/RU counts, disabled import/create, busy transitions and no disabled binding calls');
