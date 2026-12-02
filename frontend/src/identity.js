export function colorFor(id) {
  return [...id].reduce((sum, character) => sum + character.charCodeAt(0), 0) % 5
}
