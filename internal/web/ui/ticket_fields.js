export function kontoraTicketFields() {
  return {
    ticketFieldEntries() {
      return Object.entries(this.configCache?.ticket_fields || {});
    },
    ticketFieldLabel(key) {
      const field = this.configCache?.ticket_fields?.[key];
      return field?.label || key;
    },
    ticketFieldValue(key, raw) {
      const field = this.configCache?.ticket_fields?.[key];
      const label = this.ticketFieldLabel(key);
      if (!field) throw new Error(`${key} is no longer available. Reload the ticket.`);
      switch (field.type) {
        case 'bool':
          if (raw === true || raw === 'true') return true;
          if (raw === false || raw === 'false') return false;
          throw new Error(`${label}: choose true or false.`);
        case 'int': {
          const n = Number(raw);
          if (!/^-?\d+$/.test(String(raw)) || !Number.isSafeInteger(n)) throw new Error(`${label}: enter a whole number.`);
          if (n < field.min) throw new Error(`${label}: enter at least ${field.min}.`);
          if (n > field.max) throw new Error(`${label}: enter at most ${field.max}.`);
          return n;
        }
        case 'string': {
          if (typeof raw !== 'string') throw new Error(`${label}: enter text.`);
          if (field.enum?.length && !field.enum.includes(raw)) throw new Error(`${label}: choose a listed value.`);
          const length = Array.from(raw).length;
          if (length < field.min_length) throw new Error(`${label}: enter at least ${field.min_length} characters.`);
          if (length > field.max_length) throw new Error(`${label}: enter at most ${field.max_length} characters.`);
          return raw;
        }
        default: throw new Error(`${label}: unsupported ticket field type.`);
      }
    },
  };
}
