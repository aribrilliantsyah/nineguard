// Global Self-Service Reset Allowance dialog on the Quotas page (ADR 0018).
import { api } from '../api.js';
import { h, icon, formDialog, toast } from '../ui.js';

// Opens the dialog. `onChanged` runs after the value was saved so the page can reload.
export async function openSelfResetsDialog({ onChanged = () => {} } = {}) {
  let current;
  try {
    current = (await api.get('/settings/quota-self-resets')).quota_self_resets;
  } catch (e) {
    toast(`Could not load self-service resets: ${e.message}`, 'err');
    return;
  }

  const input = h('input', { class: 'input', type: 'number', min: '0', max: '100', step: '1', required: true });
  input.value = String(current);

  await formDialog({
    title: 'Self-service resets',
    body: 'How many times per window a key holder can reset an exhausted quota without admin approval. 0 turns this off.',
    fields: [
      { label: 'Resets per window', input },
      { node: h('p', { class: 'note' }, icon('alert'), 'Each self-service reset can add up to one more full quota per window. Keys with their own value are not affected.') },
    ],
    submitText: 'Save',
    onSubmit: async () => {
      const n = Number(input.value);
      if (input.value === '' || !Number.isInteger(n) || n < 0 || n > 100) throw new Error('Enter a whole number from 0 to 100.');
      await api.post('/settings/quota-self-resets', { quota_self_resets: n });
      toast('Self-service resets saved', 'ok');
      onChanged();
      return true;
    },
  });
}
