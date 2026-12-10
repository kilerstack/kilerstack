// Run: dart run example/main.dart <project url> <anon key>
import 'dart:io';

import 'package:kilerstack/kilerstack.dart';

Future<void> main(List<String> args) async {
  if (args.length != 2) {
    stderr
        .writeln('usage: dart run example/main.dart <project url> <anon key>');
    exit(64);
  }
  final client = KilerstackClient(args[0], args[1]);

  // Auth
  final email = 'demo-${DateTime.now().millisecondsSinceEpoch}@example.com';
  await client.auth.signUp(email: email, password: 'a-long-password');
  print('signed in as ${client.auth.currentUser!.email}');

  // REST (needs a table `todos` with a `title` column)
  try {
    await client.from('todos').insert({'title': 'write docs'});
    final todos = await client.from('todos').select().order('id').limit(5);
    print('todos: $todos');
  } on PostgrestException catch (e) {
    print('REST: ${e.message}');
  }

  // Realtime broadcast
  final channel = client.realtime
      .channel('demo', const RealtimeChannelConfig(self: true))
      .onBroadcast(
          event: 'hello', callback: (p) => print('got ${p['payload']}'));
  await channel.subscribeAndWait();
  await channel.sendBroadcastMessage(event: 'hello', payload: {'from': 'dart'});
  await Future<void>.delayed(const Duration(milliseconds: 300));

  await client.auth.signOut();
  await client.dispose();
}
