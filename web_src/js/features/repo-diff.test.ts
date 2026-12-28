import {initRepoDiffConversationForm} from './repo-diff.ts';

test('conversation form handler leaves fetch-action forms alone', () => {
  initRepoDiffConversationForm();
  document.body.innerHTML = `<div class="conversation-holder">
    <form class="form-fetch-action" id="apply" action="/apply"><button>Apply</button></form>
    <form class="ui form" id="reply" action="/reply"><textarea name="content"></textarea></form>
  </div>`;
  let handled = false;
  window.addEventListener('submit', (e) => {
    handled = e.defaultPrevented;
    e.preventDefault(); // Firefox submits a form on a dispatched submit event, which would leave the test page
  });
  const submit = (id: string) => {
    document.querySelector(`#${id}`)!.dispatchEvent(new SubmitEvent('submit', {bubbles: true, cancelable: true}));
    return handled;
  };
  expect(submit('apply')).toBe(false);
  expect(submit('reply')).toBe(true);
});
